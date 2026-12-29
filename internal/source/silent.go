package source

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const silentBatch = 64

// A silent source never reaches the result handler. Check a bounded batch
// before pruning history, then revalidate each decision under the same
// per-source lock and transaction as a normal fetch-dead transition.
func (s *Service) SweepSilentSubscriptions(ctx context.Context, now time.Time, days int) (int, error) {
	if days <= 0 {
		return 0, nil
	}
	db := s.db.WithContext(ctx)
	check := silentCheck{cutoff: now.Add(-time.Duration(days) * 24 * time.Hour), inbox: true}
	// Standalone SQLite databases may hold only the source and history tables.
	if db.Dialector.Name() == "sqlite" {
		check.inbox = db.Migrator().HasTable(&model.FetchInbox{})
	}
	cutoff := dbtime.Value(db, check.cutoff)
	q := db.Model(&model.Source{}).Select("id", "content_hash").
		Where("type = ? AND status = ? AND ignore_dead = ?", "subscribe", "active", false).
		Where(dbtime.Column(db, "created_at")+" <= ? AND (content_changed_at IS NULL OR "+dbtime.Column(db, "content_changed_at")+" <= ?)", cutoff, cutoff).
		Where("id NOT IN (SELECT DISTINCT source_id FROM source_fetch_histories WHERE "+dbtime.Column(db, "fetched_at")+" >= ? AND source_id IS NOT NULL)", cutoff)
	if check.inbox {
		// A pending legacy row cannot safely be attributed to one source.
		q = q.Where("NOT EXISTS (SELECT 1 FROM fetch_inbox WHERE processed_at IS NULL AND source_id IS NULL)").
			Where("id NOT IN (SELECT source_id FROM fetch_inbox WHERE processed_at IS NULL AND source_id IS NOT NULL)")
	}
	var candidates []model.Source
	if err := q.Order("created_at, id").Limit(silentBatch).Find(&candidates).Error; err != nil || len(candidates) == 0 {
		return 0, err
	}

	// Without recent successful activity, silence could be a stopped fetcher.
	// Never retire a batch then, or remove any previously used source. A
	// single never-used, unmapped subscription can still expire on its own.
	var signal int
	fetched := dbtime.Column(db, "h.fetched_at")
	if err := db.Raw(`SELECT 1 FROM source_fetch_histories h JOIN sources s ON s.id=h.source_id
		WHERE s.type='subscribe' AND s.status='active' AND h.success=true
		AND `+fetched+` BETWEEN ? AND ?
		AND (s.content_changed_at IS NULL OR `+fetched+" >= "+dbtime.Column(db, "s.content_changed_at")+`)
		LIMIT 1`, dbtime.Value(db, now.Add(-24*time.Hour)), dbtime.Value(db, now)).Scan(&signal).Error; err != nil {
		return 0, err
	}
	check.quiet = signal == 0
	if check.quiet && len(candidates) > 1 {
		return 0, nil
	}
	changed := 0
	var deferred error
	for _, src := range candidates {
		ok, err := s.markFetchDeadAndClean(ctx, src.ID, src.ContentHash, &check)
		if err != nil {
			if isLockContention(err) {
				// Reaudit5 concurrency L1: the NOWAIT table lock in
				// stillSilent loses to any in-flight admission
				// transaction. That is per-candidate bad luck, not a
				// batch failure — skip this source (it stays a
				// candidate next pass) and keep sweeping; the
				// admission usually commits within the batch.
				deferred = err
				continue
			}
			return changed, err
		}
		if ok {
			changed++
		}
	}
	return changed, deferred
}

// isLockContention reports PostgreSQL lock_not_available (55P03, the NOWAIT
// failure) and deadlock_detected (40P01): both are transient, candidate-
// scoped, and safe to defer to the next sweep.
func isLockContention(err error) bool {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState() == "55P03" || state.SQLState() == "40P01"
	}
	msg := err.Error()
	return strings.Contains(msg, "55P03") || strings.Contains(msg, "40P01") ||
		strings.Contains(msg, "could not obtain lock") || strings.Contains(msg, "deadlock detected")
}

type silentCheck struct {
	cutoff       time.Time
	inbox, quiet bool
}

// Called with the source locked. Normal fetch-dead processing runs on its
// own pending inbox item, so these extra checks belong only to the sweep.
func (c silentCheck) stillSilent(tx *gorm.DB, id uuid.UUID) (bool, error) {
	if c.inbox {
		if tx.Dialector.Name() == "postgres" {
			// Admission takes SHARE ROW EXCLUSIVE. Defer the sweep on contention
			// without blocking heartbeat, claim or completion updates.
			if err := tx.Exec("LOCK TABLE fetch_inbox IN ROW EXCLUSIVE MODE NOWAIT").Error; err != nil {
				return false, err
			}
		}
		var pending model.FetchInbox
		r := tx.Select("id").Where("processed_at IS NULL AND (source_id = ? OR source_id IS NULL)", id).Limit(1).Find(&pending)
		if r.Error != nil || r.RowsAffected != 0 {
			return false, r.Error
		}
	}
	history := tx.Model(&model.SourceFetchHistory{}).Where("source_id = ?", id)
	if !c.quiet {
		history = history.Where(dbtime.Column(tx, "fetched_at")+" >= ?", dbtime.Value(tx, c.cutoff))
	}
	var fetched model.SourceFetchHistory
	if r := history.Select("id").Limit(1).Find(&fetched); r.Error != nil || r.RowsAffected != 0 {
		return false, r.Error
	}
	if c.quiet {
		var mapping model.NodeSource
		if r := tx.Select("source_id").Where("source_id = ?", id).Limit(1).Find(&mapping); r.Error != nil || r.RowsAffected != 0 {
			return false, r.Error
		}
	}
	return true, nil
}
