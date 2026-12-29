// Package checkqueue implements at-least-once urgent delivery. A claim is
// fenced by the checker tag and the same run UUID used for HTTP retries.
package checkqueue

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const MaxQueue = 2000
const Key = "check_urgent_ids" // pre-lease installations only
var ErrLease = errors.New("invalid or superseded urgent lease")

// Serialize capacity checks, claims and acknowledgements, including the
// initially empty queue. Never hold this lock across HTTP or measurement.
// Sample lease times only after this call returns. Waiting for the lock can outlast a lease.
func lock(tx *gorm.DB) error {
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(733921, 1)").Error
}

// Called under the queue lock. Do not release a live lease: its run may
// still need it for acknowledgement even if the node has since retired.
func pruneRetired(tx *gorm.DB, now time.Time) error {
	return tx.Exec(`DELETE FROM urgent_checks WHERE `+available+` AND NOT EXISTS
 (SELECT 1 FROM nodes n WHERE n.id=urgent_checks.node_id AND n.archived_at IS NULL)`, now).Error
}

// Filter before applying MaxQueue, retaining the first occurrence in the
// operator's order. Sort the lookup keys only, for consistent row lock order.
func activeRequests(tx *gorm.DB, ids []uuid.UUID) ([]uuid.UUID, int, error) {
	unique := make([]uuid.UUID, 0, len(ids))
	live := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		if _, seen := live[id]; !seen {
			live[id] = false
			unique = append(unique, id)
		}
	}
	keys := slices.Clone(unique)
	slices.SortFunc(keys, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	for batch := range slices.Chunk(keys, 500) {
		var active []uuid.UUID
		q := tx.Model(&model.Node{}).Where("id IN ? AND archived_at IS NULL", batch).Order("id")
		if tx.Dialector.Name() == "postgres" {
			q = q.Clauses(clause.Locking{Strength: "SHARE"})
		}
		if err := q.Pluck("id", &active).Error; err != nil {
			return nil, 0, err
		}
		for _, id := range active {
			live[id] = id != uuid.Nil
		}
	}
	valid := unique[:0]
	for _, id := range unique {
		if live[id] {
			valid = append(valid, id)
		}
	}
	return valid, len(unique) - len(valid), nil
}

func ImportPending(db *gorm.DB) error {
	dropped, inactive := 0, 0
	err := db.Transaction(func(tx *gorm.DB) error {
		dropped = 0
		if err := lock(tx); err != nil {
			return err
		}
		var old model.Config
		res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("key = ?", Key).Limit(1).Find(&old)
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		var incoming []uuid.UUID
		for _, part := range strings.Split(old.Value, ",") {
			if strings.TrimSpace(part) == "" {
				continue
			}
			id, err := uuid.Parse(strings.TrimSpace(part))
			if err != nil {
				return errors.New("invalid identifier in legacy urgent queue")
			}
			incoming = append(incoming, id)
		}
		// Dead rows (archived/deleted nodes) can never be claimed; do not
		// let them consume the capacity the legacy queue migrates into
		// (reaudit4 storage L2). Only unleased rows are pruned, matching
		// Claim: a leased dead row still belongs to its run's ack
		// accounting until the lease lapses.
		if err := pruneRetired(tx, time.Now().UTC()); err != nil {
			return err
		}
		// During a rolling upgrade the new queue may already hold leases.
		// Preserve them and fill only free slots in legacy enqueue order.
		var existing []uuid.UUID
		if err := tx.Model(&model.UrgentCheck{}).Pluck("node_id", &existing).Error; err != nil {
			return err
		}
		active, skipped, err := activeRequests(tx, incoming)
		if err != nil {
			return err
		}
		inactive = skipped
		merged, added := merge(existing, active, MaxQueue)
		// Unique legacy ids that neither already existed nor fit are
		// dropped when the legacy row is deleted below; count them so
		// the loss is at least visible (reaudit4 backend M3), matching
		// Enqueue's capped_at_max_queue signal.
		kept := make(map[uuid.UUID]struct{}, len(merged))
		for _, id := range merged {
			kept[id] = struct{}{}
		}
		for _, id := range active {
			if _, ok := kept[id]; !ok {
				dropped++
			}
		}
		if added > 0 {
			rows := make([]model.UrgentCheck, added)
			for i, id := range merged[len(merged)-added:] {
				rows[i] = model.UrgentCheck{NodeID: id, CreatedAt: old.UpdatedAt}
			}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 500).Error; err != nil {
				return err
			}
		}
		return tx.Delete(&old).Error
	})
	if err == nil && inactive > 0 {
		log.Info().Int("inactive", inactive).Msg("checkqueue: skipped inactive legacy requests")
	}
	if err == nil && dropped > 0 {
		log.Error().Int("dropped", dropped).Int("max_queue", MaxQueue).
			Msg("checkqueue: legacy urgent queue overflow dropped on import; re-request those nodes if still needed")
	}
	return err
}

func Enqueue(db *gorm.DB, ids []uuid.UUID) (int, int, error) {
	r, err := EnqueueWithStats(db, ids)
	return r.Added, r.Total, err
}

// EnqueueStats distinguishes capacity (including leased rows) from the
// immediately claimable backlog observed by the pending endpoint.
type EnqueueStats struct {
	Added, Total, Pending, Inactive int
}

func EnqueueWithStats(db *gorm.DB, requested []uuid.UUID) (EnqueueStats, error) {
	var stats EnqueueStats
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := lock(tx); err != nil {
			return err
		}
		if err := pruneRetired(tx, time.Now().UTC()); err != nil {
			return err
		}
		ids, skipped, err := activeRequests(tx, requested)
		if err != nil {
			return err
		}
		stats.Inactive = skipped
		var existing []uuid.UUID
		if err := tx.Model(&model.UrgentCheck{}).Pluck("node_id", &existing).Error; err != nil {
			return err
		}
		incoming := make(map[uuid.UUID]struct{}, len(ids))
		for _, id := range ids {
			incoming[id] = struct{}{}
		}
		// A re-request for a node that is already queued — leased or waiting —
		// bumps the row's version instead of being dropped: if the row is
		// leased, the old run's acknowledgement must not swallow the newer
		// request (round 3 finding M1).
		var requeued []uuid.UUID
		for _, id := range existing {
			if _, want := incoming[id]; want {
				requeued = append(requeued, id)
				delete(incoming, id)
			}
		}
		if len(requeued) > 0 {
			if err := tx.Model(&model.UrgentCheck{}).Where("node_id IN ?", requeued).
				Updates(map[string]any{"version": gorm.Expr("version + 1"), "created_at": time.Now().UTC()}).Error; err != nil {
				return err
			}
		}
		fresh := make([]uuid.UUID, 0, len(incoming))
		for _, id := range ids {
			if _, isNew := incoming[id]; isNew {
				fresh = append(fresh, id)
			}
		}
		merged, n := merge(existing, fresh, MaxQueue)
		stats.Total, stats.Added = len(merged), n
		if n > 0 {
			rows := make([]model.UrgentCheck, n)
			for i, id := range merged[len(merged)-n:] {
				rows[i].NodeID = id
			}
			if err := tx.CreateInBatches(rows, 500).Error; err != nil {
				return err
			}
		}
		stats.Pending, err = Count(tx)
		return err
	})
	if err != nil {
		return EnqueueStats{}, err
	}
	return stats, nil
}

func merge(existing, incoming []uuid.UUID, max int) ([]uuid.UUID, int) {
	seen := make(map[uuid.UUID]struct{}, len(existing))
	out := make([]uuid.UUID, 0, len(existing))
	for _, id := range existing {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	start := len(out)
	for _, id := range incoming {
		if len(out) >= max {
			break
		}
		if _, ok := seen[id]; ok || id == uuid.Nil {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, len(out) - start
}

const available = "(lease_until IS NULL OR lease_until <= ?)"

// containsIDExpr tests membership of a cf account id in the comma-joined
// exhausted list. SQLite has instr but no strpos, and no ::text cast.
func containsIDExpr(dialect string) string {
	if dialect == "sqlite" {
		return "instr(',' || q.value || ',', ',' || n.cf_account_id || ',') > 0"
	}
	return "strpos(',' || q.value || ',', ',' || n.cf_account_id::text || ',') > 0"
}

// ReadyCountQuery is shared by enqueue, polling and pipeline health. Quota
// can change after enqueue and before Claim has stamped a delay on the row.
// Join the two singleton config keys so the count agrees with Claim even
// during that interval and immediately ignores a previous day's quota.
func ReadyCountQuery(db *gorm.DB, now time.Time) *gorm.DB {
	return db.Model(&model.UrgentCheck{}).Select("count(*)").
		Joins("JOIN nodes n ON n.id = urgent_checks.node_id AND n.archived_at IS NULL").
		Joins("LEFT JOIN configs q ON q.key = 'cf_exhausted_ids'").
		Joins("LEFT JOIN configs d ON d.key = 'cf_exhausted_day' AND d.value = ?", now.UTC().Format("2006-01-02")).
		Where(available, now.UTC()).
		Where("(n.cf_account_id IS NULL OR d.key IS NULL OR q.key IS NULL OR NOT (" + containsIDExpr(db.Dialector.Name()) + "))")
}

func Count(db *gorm.DB) (int, error) {
	var n int64
	err := ReadyCountQuery(db, time.Now()).Count(&n).Error
	return int(n), err
}

// Caller retransmits the same run ID if the response was lost. A retry must
// not absorb newer requests or extend the original deadline indefinitely.
func Claim(db *gorm.DB, tag string, run uuid.UUID, duration time.Duration) ([]model.Node, error) {
	// A sub-second (or negative) lease is not a lease: it would expire before
	// the checker could start. Refuse it loudly (P1-E).
	if duration < time.Second {
		return nil, fmt.Errorf("checkqueue: lease duration must be >= 1s, got %v", duration)
	}
	var nodes []model.Node
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := lock(tx); err != nil {
			return err
		}
		now := time.Now().UTC()
		var held []uuid.UUID
		if err := tx.Model(&model.UrgentCheck{}).Where("run_id = ? AND checker_tag = ? AND lease_until > ? AND version = claimed_version", run, tag, now).Pluck("node_id", &held).Error; err != nil {
			return err
		}
		if len(held) > 0 {
			// Held rows whose node was archived or deleted after the claim
			// are NOT dropped here (reaudit5 concurrency L3, reversing
			// audit 1-11): the row is the lease tombstone, and deleting
			// it made the subsequent empty submission fail with a
			// permanent ErrLease. Returning only the surviving nodes
			// lets the checker submit what it has; AcknowledgeRun then
			// releases the whole lease, tombstones included. A checker
			// that never submits is bounded by lease expiry.
			return tx.Where("id IN ? AND archived_at IS NULL", held).Order("id").Find(&nodes).Error
		}
		// Retry fence (R11): rows still bearing this run id mean an
		// earlier claim under it exists but is no longer returnable —
		// lease expired, every version bumped by a re-request, or a
		// different checker tag. Falling through would absorb newer
		// requests into the old run and extend its deadline; refuse
		// instead so the caller starts a fresh run.
		var fenced int64
		if err := tx.Model(&model.UrgentCheck{}).Where("run_id = ?", run).Count(&fenced).Error; err != nil {
			return err
		}
		if fenced > 0 {
			return ErrLease
		}
		var used int64
		if err := tx.Model(&model.CheckerRun{}).Where("id = ?", run).Count(&used).Error; err != nil {
			return err
		}
		if used != 0 {
			return ErrLease
		}
		// Retired/deleted IDs are terminal. Quota-limited nodes wait for reset
		// without consuming a measurement or making the pending poll spin.
		if err := pruneRetired(tx, now); err != nil {
			return err
		}
		if err := tx.Exec(`UPDATE urgent_checks SET lease_until=?, run_id=NULL, checker_tag=''
    WHERE `+available+` AND node_id IN (SELECT n.id FROM nodes n JOIN configs q ON q.key='cf_exhausted_ids'
      JOIN configs d ON d.key='cf_exhausted_day' AND d.value = ?
      WHERE `+containsIDExpr(tx.Dialector.Name())+`)`,
			now.Add(5*time.Minute), now, now.Format("2006-01-02")).Error; err != nil {
			return err
		}
		var ids []uuid.UUID
		if err := tx.Model(&model.UrgentCheck{}).Where(available, now).Order("created_at, node_id").Limit(MaxQueue).Pluck("node_id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if err := tx.Model(&model.UrgentCheck{}).Where("node_id IN ?", ids).Updates(map[string]any{
			"run_id": run, "checker_tag": tag, "lease_until": now.Add(duration),
			// The lease stamps the request version it saw: an Enqueue during the
			// lease bumps the version, and the acknowledgement spares those rows.
			"claimed_version": gorm.Expr("version"),
		}).Error; err != nil {
			return err
		}
		return tx.Where("id IN ? AND archived_at IS NULL", ids).Order("id").Find(&nodes).Error
	})
	if err != nil {
		return nil, err
	}
	return nodes, nil
}

// Acknowledge runs inside the measurement transaction. Delete only observations
// actually persisted, not skipped address families or subsequently queued IDs.
//
// A row re-requested during the lease carries a version above the one this run
// leased: the acknowledgement spares it so the newer request is measured by the
// next claim (round 3 finding M1). The caller persists the entire batch in
// this transaction. Every distinct submitted ID must have a live lease for
// this run and tag, even when only some dispatched nodes were measured.
func Acknowledge(tx *gorm.DB, tag string, run uuid.UUID, ids []uuid.UUID) error {
	if err := lock(tx); err != nil {
		return err
	}
	now := time.Now().UTC()
	res := tx.Where(`run_id = ? AND checker_tag = ? AND lease_until > ?
	  AND node_id IN ? AND version = claimed_version`, run, tag, now, ids).Delete(&model.UrgentCheck{})
	if res.Error != nil {
		return res.Error
	}
	var ours int64
	if err := tx.Model(&model.UrgentCheck{}).
		Where("run_id = ? AND checker_tag = ? AND lease_until > ? AND node_id IN ?", run, tag, now, ids).
		Count(&ours).Error; err != nil {
		return err
	}
	// The delete covers unchanged requests. The remaining matching rows
	// were requeued and must survive. A mismatch rolls back both the delete
	// and all observations in the caller's transaction.
	if len(ids) == 0 || res.RowsAffected+ours != int64(len(ids)) {
		return ErrLease
	}
	// Only still-leased rows get the one-minute delay; an expired,
	// not-yet-reclaimed lease must not be pushed back by this ack.
	if err := tx.Model(&model.UrgentCheck{}).Where("run_id = ? AND checker_tag = ? AND version = claimed_version AND lease_until > ?", run, tag, now).Updates(map[string]any{
		"run_id": nil, "checker_tag": "", "lease_until": now.Add(time.Minute),
	}).Error; err != nil {
		return err
	}
	return tx.Model(&model.UrgentCheck{}).Where("run_id = ? AND checker_tag = ? AND version > claimed_version AND lease_until > ?", run, tag, now).Updates(map[string]any{
		"run_id": nil, "checker_tag": "", "lease_until": nil,
	}).Error
}

// AcknowledgeRun releases every row leased to this run without deleting any:
// an urgent submission that persisted no observations (empty, or every node
// unknown) must still free its lease instead of holding it until expiry
// (R13/A-6). A run holding no live lease is refused like Acknowledge.
func AcknowledgeRun(tx *gorm.DB, tag string, run uuid.UUID) error {
	if err := lock(tx); err != nil {
		return err
	}
	now := time.Now().UTC()
	var ours int64
	if err := tx.Model(&model.UrgentCheck{}).
		Where("run_id = ? AND checker_tag = ? AND lease_until > ?", run, tag, now).
		Count(&ours).Error; err != nil {
		return err
	}
	if ours == 0 {
		return ErrLease
	}
	if err := tx.Model(&model.UrgentCheck{}).Where("run_id = ? AND checker_tag = ? AND version = claimed_version AND lease_until > ?", run, tag, now).Updates(map[string]any{
		"run_id": nil, "checker_tag": "", "lease_until": now.Add(time.Minute),
	}).Error; err != nil {
		return err
	}
	return tx.Model(&model.UrgentCheck{}).Where("run_id = ? AND checker_tag = ? AND version > claimed_version AND lease_until > ?", run, tag, now).Updates(map[string]any{
		"run_id": nil, "checker_tag": "", "lease_until": nil,
	}).Error
}
