package node

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/paging"
	"github.com/Eiyuuzaki/paily-on-nas/internal/sourcelock"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Service manages the node pool and implements source.NodeCleanupPort.
type Service struct {
	db *gorm.DB
}

// NewService creates a new node Service.
func NewService(db *gorm.DB) *Service {
	return &Service{db: db}
}

// RemoveSourceMappings implements source.NodeCleanupPort.
// Deletes all node_source mappings for the given sourceID and removes orphaned nodes.
// Takes the per-source lock shared with the upsert path (round 4 P0-2 / 1-3).
func (s *Service) RemoveSourceMappings(ctx context.Context, sourceID uuid.UUID) error {
	unlock := sourcelock.Lock(sourceID)
	defer unlock()
	return removeSourceMappings(ctx, s.db, sourceID)
}

// RemoveSourceMappingsTx keeps the source status and mapping deletion atomic.
func (s *Service) RemoveSourceMappingsTx(ctx context.Context, tx *gorm.DB, id uuid.UUID) error {
	return removeSourceMappings(ctx, tx, id)
}

// NodeListFilter holds filter and pagination options for listing nodes.
type NodeListFilter struct {
	Alive        *bool
	Region       *string // exact match
	Protocol     *string // comma-separated → IN query
	Server       *string // LIKE fuzzy match
	SourceID     *uuid.UUID
	MinScore     *float64
	MaxScore     *float64
	HasStreaming []string // AND-filter: all named services must be true in latest deep check
	CheckerTag   *string  // filter to nodes alive in this tag's latest run
	SortBy       string   // "region" | "score" | "" (default: created_at desc)
	SortDir      string   // "asc" | "desc"
	Page         int
	Limit        int
}

// List returns a filtered, paginated slice of nodes and the total count.
func (s *Service) List(ctx context.Context, f NodeListFilter) ([]model.Node, int64, error) {
	page, limit := paging.Normalise(f.Page, f.Limit)
	// Archived nodes stay in the table so their hash keeps blocking re-ingestion.
	// They are not part of the pool the list page is meant to show.
	q := s.db.WithContext(ctx).Model(&model.Node{}).Where("archived_at IS NULL")

	if f.Alive != nil {
		q = q.Where("alive = ?", *f.Alive)
	}
	if f.Region != nil && *f.Region != "" {
		q = q.Where("region = ?", *f.Region)
	}
	if f.Protocol != nil && *f.Protocol != "" {
		q = q.Where("protocol IN ?", splitCSV(*f.Protocol))
	}
	if f.Server != nil && *f.Server != "" {
		q = q.Where("server LIKE ?", "%"+*f.Server+"%")
	}
	if f.SourceID != nil {
		q = q.Joins("JOIN node_sources ON node_sources.node_id = nodes.id").
			Where("node_sources.source_id = ?", *f.SourceID)
	}
	if f.MinScore != nil {
		q = q.Where("score >= ?", *f.MinScore)
	}
	if f.MaxScore != nil {
		q = q.Where("score <= ?", *f.MaxScore)
	}
	if len(f.HasStreaming) > 0 {
		condition, args, ok := streamingFilterCondition(s.db.Dialector.Name(), f.HasStreaming)
		if !ok {
			q = q.Where("1 = 0")
		} else {
			// Keep filtering in SQL so bind parameters grow only with service count.
			// Materializing pool-wide node IDs into an IN list can exceed database limits.
			q = q.Where(
				"nodes.id IN (SELECT node_id FROM ("+
					"SELECT node_id, streaming_result, "+
					"ROW_NUMBER() OVER (PARTITION BY node_id ORDER BY "+dbtime.Latest(s.db, "checked_at")+") AS rn "+
					"FROM node_deep_checks"+
					") ranked WHERE rn = 1 AND "+condition+")",
				args...,
			)
		}
	}
	if f.CheckerTag != nil && *f.CheckerTag != "" {
		tag := *f.CheckerTag
		// Nodes alive in the latest COMPLETED run for this tag (latency_ms != -1).
		// A checker_run row is inserted at submission, before its CheckWork is
		// processed; a run still being processed must not become "the latest".
		// Dead-lettered work also carries finished_at, but its round never
		// completed processing, so it must not count either. A run with no
		// work row predates the outbox and completed synchronously, so only
		// an unfinished or dead-lettered work row disqualifies a run (the
		// same completed test cleanup uses).
		q = q.Where(`nodes.id IN (
			SELECT DISTINCT node_id FROM node_initial_checks
			WHERE checker_tag = ? AND latency_ms != -1
			AND check_run_id = (
				SELECT cr.id FROM checker_runs cr WHERE cr.checker_tag = ?
				  AND NOT EXISTS (SELECT 1 FROM check_works w WHERE w.run_id = cr.id
				    AND (w.finished_at IS NULL OR w.dead_lettered_at IS NOT NULL))
				ORDER BY cr.completed_at DESC, cr.id DESC LIMIT 1
			)
		)`, tag, tag)
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	dir := "DESC"
	if strings.ToUpper(f.SortDir) == "ASC" {
		dir = "ASC"
	}
	switch f.SortBy {
	case "region":
		q = q.Order("region " + dir)
	case "score":
		q = q.Order("score " + dir)
	default:
		q = q.Order("created_at DESC")
	}

	var nodes []model.Node
	if err := q.Order("nodes.id ASC").Offset((page - 1) * limit).Limit(limit).Find(&nodes).Error; err != nil {
		return nil, 0, err
	}
	return nodes, total, nil
}

// Get returns a single node by its UUID along with its associated sources.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (*model.Node, []model.Source, error) {
	var node model.Node
	if err := s.db.WithContext(ctx).Where("id = ?", id).First(&node).Error; err != nil {
		return nil, nil, err
	}

	var sources []model.Source
	if err := s.db.WithContext(ctx).
		Joins("JOIN node_sources ON node_sources.source_id = sources.id").
		Where("node_sources.node_id = ?", id).
		Find(&sources).Error; err != nil {
		return nil, nil, err
	}
	return &node, sources, nil
}

// Delete removes a node, all its source mappings, and all associated check
// history, in one transaction. Run as five loose statements, a failure
// halfway left a node without its history or history without its node, and
// only the last statement ever reported an error.
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Astra-05: take FOR UPDATE before child cleanup. This makes
		// persistRound and upsert's KEY SHARE reads wait on the parent; a
		// writer that already holds KEY SHARE finishes first, so cleanup
		// includes its children, while later writes cannot appear after it.
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var node model.Node
		if err := lock.Select("id").Where("id = ?", id).First(&node).Error; err != nil {
			return err
		}
		for _, m := range []any{&model.NodeSource{}, &model.NodeInitialCheck{}, &model.NodeDeepCheck{}, &model.NodeTagScore{}, &model.NodeTimeHealth{}} {
			if err := tx.Delete(m, "node_id = ?", id).Error; err != nil {
				return err
			}
		}
		// Reaudit5 concurrency L3: a live urgent lease row outlives its
		// node. Deleting it here made the checker's whole round fail
		// with a permanent ErrLease (the row can never come back, so
		// every retry of the same payload fails identically). The
		// retained row lets AcknowledgeRun release the lease; after
		// expiry pruneRetired reaps it as a dead-node row.
		if err := tx.Delete(&model.UrgentCheck{},
			"node_id = ? AND (run_id IS NULL OR lease_until IS NULL OR "+dbtime.Column(tx, "lease_until")+" <= ?)",
			id, dbtime.Value(tx, time.Now().UTC())).Error; err != nil {
			return err
		}
		return tx.Delete(&model.Node{}, "id = ?", id).Error
	})
}

// splitCSV splits a comma-separated string, trimming whitespace.
func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// GetInitialChecks returns paginated initial check records for a node, newest first.
// When tag is non-nil, results are filtered to that checker tag.
func (s *Service) GetInitialChecks(ctx context.Context, nodeID uuid.UUID, page, limit int, tag *string) ([]model.NodeInitialCheck, int64, error) {
	if err := s.db.WithContext(ctx).Select("id").First(&model.Node{}, "id = ?", nodeID).Error; err != nil {
		return nil, 0, err
	}
	page, limit = paging.Normalise(page, limit)
	q := s.db.WithContext(ctx).Model(&model.NodeInitialCheck{}).Where("node_id = ?", nodeID).Order(dbtime.Latest(s.db, "checked_at"))
	if tag != nil && *tag != "" {
		q = q.Where("checker_tag = ?", *tag)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var checks []model.NodeInitialCheck
	if err := q.Offset((page - 1) * limit).Limit(limit).Find(&checks).Error; err != nil {
		return nil, 0, err
	}
	return checks, total, nil
}

// GetDeepChecks returns paginated deep check records for a node, newest first.
// When tag is non-nil, results are filtered to that checker tag.
func (s *Service) GetDeepChecks(ctx context.Context, nodeID uuid.UUID, page, limit int, tag *string) ([]model.NodeDeepCheck, int64, error) {
	if err := s.db.WithContext(ctx).Select("id").First(&model.Node{}, "id = ?", nodeID).Error; err != nil {
		return nil, 0, err
	}
	page, limit = paging.Normalise(page, limit)
	q := s.db.WithContext(ctx).Model(&model.NodeDeepCheck{}).Where("node_id = ?", nodeID).Order(dbtime.Latest(s.db, "checked_at"))
	if tag != nil && *tag != "" {
		q = q.Where("checker_tag = ?", *tag)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var checks []model.NodeDeepCheck
	if err := q.Offset((page - 1) * limit).Limit(limit).Find(&checks).Error; err != nil {
		return nil, 0, err
	}
	return checks, total, nil
}

// GetLatestDeepCheck returns the most recent deep check for a node, or nil if none exists.
func (s *Service) GetLatestDeepCheck(ctx context.Context, nodeID uuid.UUID) (*model.NodeDeepCheck, error) {
	var check model.NodeDeepCheck
	err := s.db.WithContext(ctx).Where("node_id = ?", nodeID).Order(dbtime.Latest(s.db, "checked_at")).First(&check).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &check, nil
}

// streamingFilterCondition builds predicates for the latest deep-check row.
// Validation keeps unsupported service names out of JSON paths, while
// deduplication avoids spending bind parameters on equivalent service names.
func streamingFilterCondition(dialect string, services []string) (string, []any, bool) {
	// Keep SQLite and PostgreSQL truth sets aligned. SQLite needs text '1'
	// because json_extract returns JSON string "1" as SQL text, which does
	// not equal integer 1; PostgreSQL's ->> operator converts JSON values to text.
	predicate := `(CASE WHEN json_valid(streaming_result) THEN json_extract(streaming_result, '$."' || ? || '"') END) IN (1, 'true', '1')`
	if dialect == "postgres" {
		predicate = `(paily_safe_jsonb(streaming_result) ->> ?) IN ('true', '1')`
	}

	seen := make(map[string]struct{}, len(services))
	conditions := make([]string, 0, len(services))
	args := make([]any, 0, len(services))

	for _, service := range services {
		service = strings.ToLower(service)
		if service == "" || len(service) > 64 {
			return "", nil, false
		}
		// SQLite places the key inside a double-quoted JSON path label, so reject
		// quotes and path syntax characters even though the key is a bind parameter.
		for _, c := range service {
			if !((c >= 'a' && c <= 'z') ||
				(c >= '0' && c <= '9') ||
				c == '-' || c == '_' || c == '.' || c == '+') {
				return "", nil, false
			}
		}

		if _, exists := seen[service]; exists {
			continue
		}
		seen[service] = struct{}{}

		conditions = append(conditions, predicate)
		args = append(args, service)
	}

	if len(conditions) == 0 {
		return "1 = 1", nil, true
	}
	return strings.Join(conditions, " AND "), args, true
}
