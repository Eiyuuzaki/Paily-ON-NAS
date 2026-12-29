package source

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/paging"
	"github.com/Eiyuuzaki/paily-on-nas/internal/sourcelock"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Service handles source CRUD and dead-evaluation logic.
type Service struct {
	db      *gorm.DB
	cleanup NodeCleanupPort
}

// NewService creates a new source service.
func NewService(db *gorm.DB, cleanup NodeCleanupPort) *Service {
	return &Service{db: db, cleanup: cleanup}
}

// Sentinel errors the handler maps to 400/409 instead of a blanket 500
// (cross-review P2-7).
var (
	ErrEmptyContent    = errors.New("source content must not be empty")
	ErrContentConflict = errors.New("source content duplicates another source")
	ErrSourceDeleted   = errors.New("source was deleted before fetch history could be written")
	// ErrStaleContentVersion is model.ErrStaleContentVersion (F01).
	ErrStaleContentVersion = model.ErrStaleContentVersion
	// ErrInvalidUsage marks usage reports that no retry can fix; the
	// fetcher logs and continues instead of retrying.
	ErrInvalidUsage = errors.New("invalid usage")
)

// Create creates a new source, deduplicating by type+content.
// Returns (source, alreadyExisted, error).
//
// Dedup rides on the (type, content_hash) unique index: the lookup is a
// fast path, and a lost insert race re-reads the winner instead of
// surfacing a unique-violation error (verify V-sources).
func (s *Service) Create(ctx context.Context, typ, identifier, info, content string) (*model.Source, bool, error) {
	// Defensive copy of the handler's validation (S6/S7): an unknown type
	// would create a source that is silently never fetched or judged dead.
	if (typ != "subscribe" && typ != "node") || content == "" {
		return nil, false, errors.New("invalid source type or empty content")
	}
	hash := model.ContentHashFor(content)
	find := func() (*model.Source, bool, error) {
		var existing model.Source
		err := s.db.WithContext(ctx).
			Where("type = ? AND content_hash = ?", typ, hash).
			First(&existing).Error
		if err == nil {
			if existing.Content == content {
				return &existing, true, nil
			}
			// Hash collision (practically impossible): not the same source.
			return nil, false, nil
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false, nil
		}
		// Any other error used to be read as "not there yet" and went on to
		// insert a second source with the same content.
		return nil, false, fmt.Errorf("source lookup: %w", err)
	}
	if existing, found, err := find(); err != nil {
		return nil, false, err
	} else if found {
		return existing, true, nil
	}

	now := time.Now()
	src := &model.Source{
		ID:          uuid.New(),
		Type:        typ,
		Identifier:  identifier,
		Info:        info,
		Content:     content,
		ContentHash: hash,
		Status:      "active",
		IgnoreDead:  false,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.db.WithContext(ctx).Create(src).Error; err != nil {
		if existing, found, ferr := find(); ferr == nil && found {
			return existing, true, nil
		}
		return nil, false, err
	}
	return src, false, nil
}

// ListFilter defines query filters for List.
type ListFilter struct {
	Type       string
	Status     string
	Identifier string // LIKE %value%
	Info       string // LIKE %value%
	SortBy     string // "node_count" | "" (default: created_at desc)
	SortDir    string // "asc" | "desc"
	Page       int
	Limit      int
}

// escapeLikePattern escapes LIKE wildcards so identifier/info searches match
// literally. It must be used with ESCAPE '\'.
func escapeLikePattern(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '%', '_':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// List returns paginated sources matching the given filters.
func (s *Service) List(ctx context.Context, f ListFilter) ([]model.Source, int64, error) {
	page, limit := paging.Normalise(f.Page, f.Limit)
	q := s.db.WithContext(ctx).Model(&model.Source{})
	if f.Type != "" {
		q = q.Where("type = ?", f.Type)
	}
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.Identifier != "" {
		q = q.Where("identifier LIKE ? ESCAPE '\\'", "%"+escapeLikePattern(f.Identifier)+"%")
	}
	if f.Info != "" {
		q = q.Where("info LIKE ? ESCAPE '\\'", "%"+escapeLikePattern(f.Info)+"%")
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
	case "node_count":
		// Keep the latest successful history by id, matching LatestFetchNodeCounts.
		// Project only source_id and node_count so source filters stay unambiguous.
		q = q.Joins(`LEFT JOIN (
			SELECT h.source_id, h.node_count FROM source_fetch_histories h
			JOIN (` + latestSuccessfulFetch(s.db) + ` GROUP BY hist.source_id) last_success
			  ON h.id = last_success.latest_id
		) latest ON latest.source_id = sources.id`).
			Order("(latest.node_count IS NULL), latest.node_count " + dir + ", sources.id")
	default:
		// Astra-07: timestamps can tie; id keeps pagination deterministic.
		q = q.Order(clause.OrderBy{Columns: []clause.OrderByColumn{
			{Column: clause.Column{Name: "created_at"}, Desc: true},
			{Column: clause.Column{Name: "id"}},
		}})
	}

	var sources []model.Source
	if err := q.Offset((page - 1) * limit).Limit(limit).Find(&sources).Error; err != nil {
		return nil, 0, err
	}
	return sources, total, nil
}

// Get returns a single source by ID.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (*model.Source, error) {
	return getSource(ctx, s.db, id)
}

func getSource(ctx context.Context, db *gorm.DB, id uuid.UUID) (*model.Source, error) {
	var src model.Source
	if err := db.WithContext(ctx).First(&src, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &src, nil
}

// Update updates a source's identifier, info, content and/or priority.
func (s *Service) Update(ctx context.Context, id uuid.UUID, identifier, info, content *string, priority *int) (*model.Source, error) {
	var updated *model.Source
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Serialize content switches with usage updates and other edits:
		// the baseline-reset decision must read the locked row, or two
		// concurrent identical edits can clear an established baseline
		// twice (R9-02). SQLite has no row FOR UPDATE; its transaction
		// read is used.
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var current model.Source
		if err := lock.Where("id = ?", id).First(&current).Error; err != nil {
			return err
		}
		updates := map[string]any{"updated_at": time.Now()}
		if identifier != nil {
			updates["identifier"] = *identifier
		}
		if info != nil {
			updates["info"] = *info
		}
		if content != nil {
			// Create rejects empty content; Update used to accept it and
			// blank the source (cross-review P2-7).
			if *content == "" {
				return ErrEmptyContent
			}
			hash := model.ContentHashFor(*content)
			// Precheck the (type, content_hash) dedup key so a duplicate
			// edit is a 409, not a unique-index 500. Hash equality alone is
			// not duplication — Create's find() also requires the content
			// itself to match (hash collision is not the same source).
			var count int64
			if err := tx.Model(&model.Source{}).
				Where("type = ? AND content_hash = ? AND id <> ? AND content = ?", current.Type, hash, id, *content).
				Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				return ErrContentConflict
			}
			updates["content"] = *content
			updates["content_hash"] = hash
			if hash != current.ContentHash {
				updates["content_changed_at"] = updates["updated_at"]
				// A5: a content change is a subscription switch. Reset the
				// usage baseline in the same UPDATE so the new
				// subscription's counters are never booked against the old
				// one's ledger; settled daily history is untouched.
				updates["upload"] = 0
				updates["download"] = 0
				updates["total"] = 0
				updates["expire"] = 0
				updates["usage_epoch"] = ""
			}
		}
		if priority != nil {
			p := *priority
			if p < 0 {
				p = 0
			}
			if p > 9 {
				p = 9
			}
			updates["priority"] = p
		}
		if err := tx.Model(&model.Source{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return err
		}
		var err error
		updated, err = getSource(ctx, tx, id)
		return err
	})
	if err != nil {
		// A concurrent edit can still win the race between precheck and
		// update; the unique index is the backstop, mapped to the same
		// conflict instead of a 500.
		message := strings.ToLower(err.Error())
		if errors.Is(err, gorm.ErrDuplicatedKey) ||
			strings.Contains(message, "duplicate key") ||
			strings.Contains(message, "duplicated key") ||
			strings.Contains(message, "unique constraint") {
			return nil, ErrContentConflict
		}
		return nil, err
	}
	return updated, nil
}

// UpdateUsage stores subscription quota info from the subscription-userinfo header.
//
// 同时承担"机场自动识别"：subscription-userinfo 是 sing-box / clash 生态里
// 付费机场的事实标准，公益订阅基本不会返回它。报告带 total 或 expire
// （计费证据）时认为该源是机场，把 priority 提升到 1（仅当它当前还是 0）；
// 仅含 upload/download 或全零的报告不触发识别。
//
// 这个判定很保守 —— 不带额度头的机场不会被识别，需要导入后在前端手动切换
// 优先级。这是有意的：误判的代价比漏判高（机场被当公益会稀释订阅质量）。
func (s *Service) UpdateUsage(ctx context.Context, id uuid.UUID, contentHash string, upload, download, total, expire int64) error {
	if upload < 0 || download < 0 || total < 0 || expire < 0 {
		return fmt.Errorf("usage values must be non-negative: %w", ErrInvalidUsage)
	}
	// Clamp absurd counters: repeated near-MaxInt64 reset reports would
	// overflow the daily ledger addition in PostgreSQL and wedge this
	// source's baseline forever. 2^55 bytes is far beyond any real plan.
	const maxUsageCounter = int64(1) << 55
	for _, v := range []*int64{&upload, &download, &total} {
		if *v > maxUsageCounter {
			log.Warn().Str("source_id", id.String()).Int64("reported", *v).
				Msg("source: usage counter clamped to sane ceiling")
			*v = maxUsageCounter
		}
	}
	// One transaction, and on PostgreSQL the source row is locked first. Two
	// reports for the same source used to read the same previous values and
	// each add the same delta to today's traffic.
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			lock = tx.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var prev model.Source
		if err := lock.Select("content_hash", "usage_epoch", "upload", "download", "total", "expire").
			Where("id = ?", id).First(&prev).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrSourceDeleted
			}
			// Inside a transaction a failed read cannot be logged and skipped:
			// on PostgreSQL every later statement would be refused.
			return err
		}

		// A5: a report captured under a superseded subscription content
		// version must not touch the new baseline.
		if contentHash != "" && contentHash != prev.ContentHash {
			return nil
		}
		// A5: the first report of a content epoch only establishes the
		// baseline; its cumulative counters belong to the new
		// subscription's past and are not booked into today's ledger.
		// Legacy rows predate usage_epoch: an empty epoch with non-zero
		// counters means the counters accumulated under the current
		// content hash, so their delta books normally below. A content
		// switch zeroes the counters (see Update), so switched rows
		// still re-baseline here.
		legacyEpoch := prev.UsageEpoch == "" &&
			(prev.Upload > 0 || prev.Download > 0 || prev.Total > 0 || prev.Expire > 0)
		if prev.UsageEpoch != prev.ContentHash && !legacyEpoch {
			updates := map[string]any{
				"upload":      upload,
				"download":    download,
				"total":       total,
				"expire":      expire,
				"usage_epoch": prev.ContentHash,
				"updated_at":  time.Now(),
			}
			if total > 0 || expire > 0 {
				if err := tx.Model(&model.Source{}).
					Where("id = ? AND priority = ?", id, 0).
					Update("priority", 1).Error; err != nil {
					return fmt.Errorf("auto priority bump: %w", err)
				}
			}
			return tx.Model(&model.Source{}).Where("id = ?", id).Updates(updates).Error
		}

		// F1-8: Heal corrupt usage fields independently. Preserving a valid expiry
		// keeps counter deltas within the known billing period and avoids booking
		// the full counters again. A corrupt expiry forces a reset because the
		// previous billing period is unknown. If another valid counter makes the
		// report stale, persist the healed baseline before returning; otherwise
		// the corrupt values would remain stored and every report would trigger
		// the same warning.
		baselineWasCorrupt := prev.Upload < 0 || prev.Download < 0 || prev.Total < 0 || prev.Expire < 0
		expireWasCorrupt := prev.Expire < 0
		if baselineWasCorrupt {
			log.Warn().
				Str("source_id", id.String()).
				Int64("prev_upload", prev.Upload).
				Int64("prev_download", prev.Download).
				Int64("prev_total", prev.Total).
				Int64("prev_expire", prev.Expire).
				Msg("source: corrupt stored usage baseline fields reset individually; report evaluated against healed baseline")

			if prev.Upload < 0 {
				prev.Upload = 0
			}
			if prev.Download < 0 {
				prev.Download = 0
			}
			if prev.Total < 0 {
				prev.Total = 0
			}
			if prev.Expire < 0 {
				prev.Expire = 0
			}
		}

		persistHealedBaseline := func() error {
			if !baselineWasCorrupt {
				return nil
			}

			healedUpdates := map[string]any{
				"upload":     prev.Upload,
				"download":   prev.Download,
				"total":      prev.Total,
				"expire":     prev.Expire,
				"updated_at": time.Now(),
			}
			if err := tx.Model(&model.Source{}).
				Where("id = ?", id).
				Updates(healedUpdates).Error; err != nil {
				return fmt.Errorf("persist healed usage baseline: %w", err)
			}
			return nil
		}

		// A report without an expiry does not erase a known billing period.
		if expire == 0 {
			expire = prev.Expire
		}
		// Reset rule (audit 9-6): a larger expire means a new billing
		// period whose counters restarted at zero, so the full cumulative
		// value is this period's usage. Within one period, a report whose
		// cumulative values went backwards is stale (out-of-order or
		// retransmitted): ignore it entirely — overwriting the baseline
		// with the lower value would bill the difference a second time
		// when the current report arrives again. A smaller expire is an
		// older period's report and is likewise ignored. prev.Expire == 0
		// (no period ever recorded) never counts as a reset.
		if expire < prev.Expire {
			if err := persistHealedBaseline(); err != nil {
				return err
			}
			return nil
		}
		reset := expireWasCorrupt || (prev.Expire > 0 && expire > prev.Expire)
		if !reset && (upload < prev.Upload || download < prev.Download) {
			if err := persistHealedBaseline(); err != nil {
				return err
			}
			return nil
		}

		updates := map[string]any{
			"upload":      upload,
			"download":    download,
			"total":       total,
			"expire":      expire,
			"usage_epoch": prev.ContentHash,
			"updated_at":  time.Now(),
		}

		// 只影响 priority = 0 的源，避免覆盖用户手动设过的值（包括手动设为 2 的最高优先级）。
		if total > 0 || expire > 0 {
			if err := tx.Model(&model.Source{}).
				Where("id = ? AND priority = ?", id, 0).
				Update("priority", 1).Error; err != nil {
				return fmt.Errorf("auto priority bump: %w", err)
			}
		}

		// ── 额度差值 → source_traffic_daily ────────────────────────────────────────
		// subscription-userinfo 是累计值；两次 fetch 的差值是来源上报的用量增量。
		// 首次观测已在上方 epoch 分支只建基线不入账；走到这里基线必然已知
		// （epoch 已建立或 legacy 行），哪怕基线全零——首报 0、次报 100 时
		// 这 100 是真实增量，按旧值非零才入账会把它永久漏记。
		// 同期回退报告已在上方整体忽略；新计费期（reset）按新累计值入账。
		{
			// Both operands are non-negative and new >= previous here,
			// so the subtraction cannot overflow (verify 9-S07).
			dUpload, dDownload := upload, download
			if !reset {
				dUpload -= prev.Upload
				dDownload -= prev.Download
			}
			if dUpload > 0 || dDownload > 0 {
				now := time.Now()
				today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
				daily := model.SourceTrafficDaily{SourceID: id, Day: today, Upload: dUpload, Download: dDownload, UpdatedAt: now}
				// The ledger and cumulative baseline must advance in the same commit.
				if err := tx.Clauses(clause.OnConflict{
					Columns: []clause.Column{{Name: "source_id"}, {Name: "day"}},
					DoUpdates: clause.Assignments(map[string]any{
						"upload":     gorm.Expr("source_traffic_daily.upload + EXCLUDED.upload"),
						"download":   gorm.Expr("source_traffic_daily.download + EXCLUDED.download"),
						"updated_at": now,
					}),
				}).Create(&daily).Error; err != nil {
					return fmt.Errorf("record daily usage: %w", err)
				}
			}
		}

		return tx.Model(&model.Source{}).
			Where("id = ?", id).
			Updates(updates).Error
	})
}

// Delete deletes a source, its fetch histories, and its node mappings in
// one transaction: a failure part-way must not leave a source whose
// mappings or history were already destroyed (audit 9-4).
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	unlock := sourcelock.Lock(id)
	defer unlock()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Astra-05: lock the parent before child cleanup. A history writer
		// already holding KEY SHARE finishes first and its row is included in
		// cleanup; a writer arriving after FOR UPDATE waits, then sees the
		// missing-parent sentinel and creates no orphan history.
		var src model.Source
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := lock.Select("id").Where("id = ?", id).First(&src).Error; err != nil {
			return err
		}
		if err := s.cleanup.RemoveSourceMappingsTx(ctx, tx, id); err != nil {
			log.Error().Err(err).Str("source_id", id.String()).Msg("node cleanup failed during source delete")
			return fmt.Errorf("remove source mappings: %w", err)
		}
		if err := tx.Where("source_id = ?", id).Delete(&model.SourceFetchHistory{}).Error; err != nil {
			return fmt.Errorf("delete fetch history: %w", err)
		}
		// SourceTrafficDaily is intentionally retained: it is the historical
		// subscription-usage ledger, and deleting a source must not rewrite
		// past totals. The traffic endpoint labels rows whose source no
		// longer exists with source_deleted=true and priority=null.
		return tx.Delete(&model.Source{}, "id = ?", id).Error
	})
}

// SetIgnoreDead sets the ignore_dead flag of a source.
func (s *Service) SetIgnoreDead(ctx context.Context, id uuid.UUID, ignoreDead bool) (*model.Source, error) {
	var source *model.Source

	// F10: perform the lock, update, and read-back in one transaction so an
	// error cannot be reported after the change has already been committed.
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
		}

		var current model.Source
		if err := lock.Where("id = ?", id).First(&current).Error; err != nil {
			return err
		}

		result := tx.Model(&model.Source{}).
			Where("id = ?", id).
			Updates(map[string]any{"ignore_dead": ignoreDead, "updated_at": time.Now()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}

		var err error
		source, err = getSource(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return source, nil
}

// MarkDeadAndClean marks a source as dead and triggers node cleanup.
// The status flip is guarded by a conditional UPDATE so that if two callers
// race (e.g. fetcher and checker both evaluate the same source as dead), only
// the one whose UPDATE actually changes a row proceeds to run cleanup.
// C-M2: the node-dead verdict is re-evaluated under sourcelock inside the
// transaction. Check-evidence writes do not take sourcelock, so this narrows
// their race window to the transaction duration rather than closing it absolutely.
func (s *Service) MarkDeadAndClean(ctx context.Context, id uuid.UUID) (bool, error) {
	// The per-source lock is shared with node.UpsertFromFetchResult: an
	// in-flight upsert that read status=active before this flip must finish
	// before cleanup runs, or it would write new mappings for a condemned
	// source (round 4 P0-2 / 1-2).
	unlock := sourcelock.Lock(id)
	defer unlock()
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		dead, err := checkNodeDead(ctx, tx, id, true)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if !dead {
			return nil
		}
		result := tx.Model(&model.Source{}).
			Where("id = ? AND status = ? AND ignore_dead = ?", id, "active", false).
			Updates(map[string]any{"status": "dead", "updated_at": time.Now()})
		if result.Error != nil {
			return result.Error
		}
		changed = result.RowsAffected > 0
		if !changed {
			// Another caller marked it dead or the operator enabled ignore_dead.
			return nil
		}
		return s.cleanup.RemoveSourceMappingsTx(ctx, tx, id)
	})
	return changed && err == nil, err
}

// MarkFetchDeadAndClean is the fetch-dead path's version of MarkDeadAndClean.
// It re-evaluates the verdict under the same per-source lock AddFetchHistory
// takes, so the evidence read and the conditional death update cannot
// straddle a history write: a success recorded in between vetoes the death
// instead of the stale verdict flipping the source (9-F05 TOCTOU). The
// returned bool reports whether this call actually flipped the source
// (audit 9-11).
func (s *Service) MarkFetchDeadAndClean(ctx context.Context, id uuid.UUID) (bool, error) {
	return s.MarkFetchDeadAndCleanVersioned(ctx, id, "")
}

// MarkFetchDeadAndCleanVersioned is MarkFetchDeadAndClean fenced by the
// content version the fetch result was captured under: if the source has
// switched subscription since, the verdict belongs to the old version and
// is skipped under the source row lock (F01). An empty contentHash is a
// legacy row and is treated as the current version.
func (s *Service) MarkFetchDeadAndCleanVersioned(ctx context.Context, id uuid.UUID, contentHash string) (bool, error) {
	return s.markFetchDeadAndClean(ctx, id, contentHash, nil)
}

func (s *Service) markFetchDeadAndClean(ctx context.Context, id uuid.UUID, contentHash string, silent *silentCheck) (bool, error) {
	unlock := sourcelock.Lock(id)
	defer unlock()
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if contentHash != "" || silent != nil {
			lock := tx
			if tx.Dialector.Name() == "postgres" {
				lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			var src model.Source
			if err := lock.Select("content_hash").Where("id = ?", id).First(&src).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}
			if src.ContentHash != contentHash {
				return nil
			}
		}
		if silent != nil {
			if ok, err := silent.stillSilent(tx, id); err != nil || !ok {
				return err
			}
		}
		dead, err := CheckFetchDead(ctx, tx, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// C-M2: like the node path, a concurrently deleted source is a no-op.
			return nil
		}
		if err != nil {
			return err
		}
		if !dead {
			return nil
		}
		result := tx.Model(&model.Source{}).
			Where("id = ? AND status = ? AND ignore_dead = ?", id, "active", false).
			Updates(map[string]any{"status": "dead", "updated_at": time.Now()})
		if result.Error != nil {
			return result.Error
		}
		changed = result.RowsAffected > 0
		if !changed {
			return nil
		}
		return s.cleanup.RemoveSourceMappingsTx(ctx, tx, id)
	})
	return changed && err == nil, err
}

// EvaluateFetchDead delegates to CheckFetchDead with the service's db.
// It is a pure read — no DB writes.
func (s *Service) EvaluateFetchDead(ctx context.Context, sourceID uuid.UUID) (bool, error) {
	return CheckFetchDead(ctx, s.db, sourceID)
}

// AddFetchHistory inserts a fetch history record. When inboxID is provided,
// the unique InboxID index makes retries of that inbox item a no-op.
func (s *Service) AddFetchHistory(ctx context.Context, sourceID uuid.UUID, success bool, nodeCount int, inboxIDs ...uuid.UUID) error {
	return s.AddFetchHistoryVersioned(ctx, sourceID, success, nodeCount, "", inboxIDs...)
}

// AddFetchHistoryVersioned is AddFetchHistory fenced by the content
// version the fetch result was captured under. The version is compared
// under the parent row lock, before the history write, so a late result
// from a superseded subscription records nothing and returns
// ErrStaleContentVersion (F01). An empty contentHash is a legacy row and
// is treated as the current version.
func (s *Service) AddFetchHistoryVersioned(ctx context.Context, sourceID uuid.UUID, success bool, nodeCount int, contentHash string, inboxIDs ...uuid.UUID) error {
	if nodeCount < 0 {
		return errors.New("fetch history node count must be non-negative")
	}
	// Same per-source lock as the death paths: a success must not land
	// between a death verdict's evidence read and its status flip (9-5).
	unlock := sourcelock.Lock(sourceID)
	defer unlock()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Astra-05: KEY SHARE on the parent serializes this write with
		// Delete's FOR UPDATE. A missing parent is the sentinel that returns
		// ErrSourceDeleted instead of allowing an orphan history row.
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			lock = lock.Clauses(clause.Locking{Strength: "KEY SHARE"})
		}
		var src model.Source
		if err := lock.Select("id", "content_hash").Where("id = ?", sourceID).First(&src).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrSourceDeleted
			}
			return err
		}
		if contentHash != "" && contentHash != src.ContentHash {
			return ErrStaleContentVersion
		}

		h := &model.SourceFetchHistory{
			SourceID:  sourceID,
			Success:   success,
			NodeCount: nodeCount,
			FetchedAt: time.Now(),
		}
		if len(inboxIDs) > 0 {
			h.InboxID = &inboxIDs[0]
			return tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "inbox_id"}},
				DoNothing: true,
			}).Create(h).Error
		}
		return tx.Create(h).Error
	})
}

// LatestFetchNodeCounts returns the node_count from the most recent successful
// fetch for each source ID in the provided list. Sources with no successful
// fetch record are absent from the returned map.
//
// Uses a JOIN on MAX(id) instead of DISTINCT ON so that the query is
// compatible with both PostgreSQL and SQLite.
func (s *Service) LatestFetchNodeCounts(ctx context.Context, sourceIDs []uuid.UUID) (map[uuid.UUID]int, error) {
	if len(sourceIDs) == 0 {
		return map[uuid.UUID]int{}, nil
	}
	type row struct {
		SourceID  uuid.UUID
		NodeCount int
	}
	var rows []row
	err := s.db.WithContext(ctx).Raw(`
		SELECT s.source_id, s.node_count
		FROM source_fetch_histories s
		INNER JOIN (`+latestSuccessfulFetch(s.db)+`
			AND hist.source_id IN (?) GROUP BY hist.source_id
		) t ON s.id = t.latest_id
	`, sourceIDs).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	m := make(map[uuid.UUID]int, len(rows))
	for _, r := range rows {
		m[r.SourceID] = r.NodeCount
	}
	return m, nil
}

// List ordering and the displayed counts must select the same history row.
func latestSuccessfulFetch(db *gorm.DB) string {
	return `
	SELECT hist.source_id, MAX(hist.id) AS latest_id
	FROM source_fetch_histories hist
	JOIN sources src ON src.id = hist.source_id
	WHERE hist.success = true
	  AND (src.content_changed_at IS NULL OR ` + dbtime.Column(db, "hist.fetched_at") + " >= " + dbtime.Column(db, "src.content_changed_at") + ")"
}

// AliveNodeCounts returns how many nodes of each source are currently alive,
// read straight from nodes.alive so it always matches what the node list and
// the distribution selector see. Sources with no alive node are absent from
// the map, so callers must treat a missing key as 0 rather than "unknown".
//
// Nodes and sources are many-to-many (node_sources), so a node shared by two
// sources counts once for each of them -- the same way the node list reports it.
func (s *Service) AliveNodeCounts(ctx context.Context, sourceIDs []uuid.UUID) (map[uuid.UUID]int, error) {
	counts, err := s.CurrentNodeCounts(ctx, sourceIDs)
	if err != nil {
		return nil, err
	}
	alive := make(map[uuid.UUID]int, len(counts))
	for id, count := range counts {
		if count.Alive > 0 {
			alive[id] = count.Alive
		}
	}
	return alive, nil
}

type NodeCounts struct {
	SourceID uuid.UUID
	Alive    int
	Total    int
}

// CurrentNodeCounts measures both sides of the ratio in the same snapshot.
func (s *Service) CurrentNodeCounts(ctx context.Context, sourceIDs []uuid.UUID) (map[uuid.UUID]NodeCounts, error) {
	counts := make(map[uuid.UUID]NodeCounts, len(sourceIDs))
	if len(sourceIDs) == 0 {
		return counts, nil
	}
	var rows []NodeCounts
	err := s.db.WithContext(ctx).Raw(`
		SELECT ns.source_id, COUNT(*) AS total,
		       SUM(CASE WHEN n.alive THEN 1 ELSE 0 END) AS alive
		FROM node_sources ns JOIN nodes n ON n.id = ns.node_id
		WHERE ns.source_id IN (?) AND n.archived_at IS NULL
		GROUP BY ns.source_id`, sourceIDs).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		counts[row.SourceID] = row
	}
	return counts, nil
}

// ActiveSources returns all non-dead sources (for the fetcher to poll).
func (s *Service) ActiveSources(ctx context.Context) ([]model.Source, error) {
	var sources []model.Source
	if err := s.db.WithContext(ctx).Where("status = ?", "active").Find(&sources).Error; err != nil {
		return nil, err
	}
	return sources, nil
}
