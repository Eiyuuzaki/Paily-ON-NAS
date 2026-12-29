package source

import (
	"context"
	"errors"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CheckNodeDead evaluates dead logic ② for a source.
// It is a pure read — no DB writes, no side effects.
//
// Triggered after checker submits results. Examines initial_check history of
// all nodes mapped to this source to determine if the source is effectively dead.
//
// Path A — date-window-based full dead:
//
//	windowStart = now - node_dead_window_days
//	lowerBound = max(source.created_at, current mappings' created_at)
//	IF oldest check record for mapped nodes since lowerBound
//	   predates windowStart (this source-and-mapping-set has been observed
//	   for a full window)
//	AND every record within [windowStart, now] has latency_ms == -1 → dead
//
// 9-S10: bound evidence to "since this source-and-mapping-set existed".
// New sources can share nodes carrying old failures, and an old source
// can acquire new mappings to nodes with pre-association failures. Neither
// history is evidence that this source's current mapping set was observed.
//
// Path B — expiry / long-silence:
//
//	IF lowerBound <= now - node_dead_window_days // current mapping set is old enough
//	AND (no initial_check records for mapped nodes
//	     OR latest_checked_at <= now - node_dead_window_days) → dead
//
// Returns true if the source should be marked dead.
func CheckNodeDead(ctx context.Context, db *gorm.DB, sourceID uuid.UUID) (bool, error) {
	return checkNodeDead(ctx, db, sourceID, false)
}

func checkNodeDead(ctx context.Context, db *gorm.DB, sourceID uuid.UUID, lockSource bool) (bool, error) {
	var src model.Source
	q := db.WithContext(ctx)
	if lockSource && db.Dialector.Name() == "postgres" {
		// Serialize the final decision with a replacement of this content.
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.First(&src, "id = ?", sourceID).Error; err != nil {
		return false, err
	}
	if src.Status == "dead" || src.IgnoreDead {
		return false, nil
	}

	limits, err := settings.Limits(ctx, db, map[string]int{"node_dead_window_days": 4})
	if err != nil {
		return false, err
	}
	if limits["node_dead_window_days"] == 0 {
		return false, nil // disabled, not an observation window starting now
	}
	windowDur := time.Duration(limits["node_dead_window_days"]) * 24 * time.Hour
	now := time.Now().UTC()
	windowStart := now.Add(-windowDur)

	// 9-S10: load IDs and association times together so evidence predating
	// the current mapping set cannot condemn an old source with new mappings.
	var mappings []model.NodeSource
	if err := db.WithContext(ctx).Model(&model.NodeSource{}).
		Select("node_id", "created_at").
		Where("source_id = ?", sourceID).Find(&mappings).Error; err != nil {
		return false, err
	}
	lowerBound := src.CreatedAt
	if src.ContentChangedAt != nil && src.ContentChangedAt.After(lowerBound) {
		lowerBound = *src.ContentChangedAt
	}
	nodeIDs := make([]uuid.UUID, 0, len(mappings))
	for _, mapping := range mappings {
		nodeIDs = append(nodeIDs, mapping.NodeID)
		// Zero timestamps from pre-backfill mappings do not move the bound.
		if mapping.CreatedAt.After(lowerBound) {
			lowerBound = mapping.CreatedAt
		}
	}
	if len(nodeIDs) == 0 {
		// No mappings: use the start of the current observation window.
		threshold := time.Now().Add(-windowDur)
		if lowerBound.Before(threshold) || lowerBound.Equal(threshold) {
			return true, nil
		}
		return false, nil
	}

	const batchSize = 10000
	checked := dbtime.Column(db, "checked_at")
	lower := dbtime.Value(db, lowerBound.UTC())

	// Find the oldest check since this source-and-mapping-set
	// existed, so shared nodes' pre-association failures cannot satisfy coverage.
	var oldest model.NodeInitialCheck
	oldestErr := gorm.ErrRecordNotFound
	for _, batch := range chunkUUIDs(nodeIDs, batchSize) {
		var candidate model.NodeInitialCheck
		err := db.WithContext(ctx).
			Where("node_id IN ? AND "+checked+" >= ?", batch, lower).
			Order(checked + " ASC").
			First(&candidate).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			return false, err
		}
		if errors.Is(oldestErr, gorm.ErrRecordNotFound) || candidate.CheckedAt.Before(oldest.CheckedAt) {
			oldest = candidate
			oldestErr = nil
		}
	}
	if oldestErr != nil && !errors.Is(oldestErr, gorm.ErrRecordNotFound) {
		return false, oldestErr
	}

	// Find the latest check for Path B, bounded to the current mapping set.
	var latest model.NodeInitialCheck
	latestErr := gorm.ErrRecordNotFound
	for _, batch := range chunkUUIDs(nodeIDs, batchSize) {
		var candidate model.NodeInitialCheck
		err := db.WithContext(ctx).
			Where("node_id IN ? AND "+checked+" >= ?", batch, lower).
			Order(checked + " DESC").
			First(&candidate).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			return false, err
		}
		if errors.Is(latestErr, gorm.ErrRecordNotFound) || candidate.CheckedAt.After(latest.CheckedAt) {
			latest = candidate
			latestErr = nil
		}
	}
	if latestErr != nil && !errors.Is(latestErr, gorm.ErrRecordNotFound) {
		return false, latestErr
	}

	// Path A: oldest record predates windowStart → at least window_days of history exist.
	// Evaluate all records within [windowStart, now]; if every node check failed → dead.
	if oldestErr == nil && oldest.CheckedAt.Before(windowStart) {
		hasWindowHistory := false
		hasAliveInWindow := false
		for _, batch := range chunkUUIDs(nodeIDs, batchSize) {
			var count int64
			if err := db.WithContext(ctx).
				Model(&model.NodeInitialCheck{}).
				Where("node_id IN ? AND "+checked+" BETWEEN ? AND ?", batch, dbtime.Value(db, windowStart.UTC()), dbtime.Value(db, now)).
				Count(&count).Error; err != nil {
				return false, err
			}
			if count == 0 {
				continue
			}
			hasWindowHistory = true

			var aliveRow model.NodeInitialCheck
			err := db.WithContext(ctx).
				Select("id").
				Where("node_id IN ? AND "+checked+" BETWEEN ? AND ? AND latency_ms != ?", batch, dbtime.Value(db, windowStart.UTC()), dbtime.Value(db, now), -1).
				Take(&aliveRow).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return false, err
			}
			if err == nil {
				hasAliveInWindow = true
				break
			}
		}
		if hasWindowHistory && !hasAliveInWindow {
			return true, nil
		}
	}

	// Path B: expiry / long-silence check.
	setOldEnough := !lowerBound.After(windowStart)
	if !setOldEnough {
		return false, nil
	}
	if errors.Is(latestErr, gorm.ErrRecordNotFound) {
		// No checks since the current mapping set existed.
		return true, nil
	}
	if !latest.CheckedAt.After(windowStart) {
		// Current mapping set's last check was too long ago.
		return true, nil
	}

	return false, nil
}

func chunkUUIDs(ids []uuid.UUID, batchSize int) [][]uuid.UUID {
	if len(ids) == 0 {
		return nil
	}
	if batchSize <= 0 || len(ids) <= batchSize {
		return [][]uuid.UUID{ids}
	}
	batches := make([][]uuid.UUID, 0, (len(ids)+batchSize-1)/batchSize)
	for start := 0; start < len(ids); start += batchSize {
		end := start + batchSize
		if end > len(ids) {
			end = len(ids)
		}
		batches = append(batches, ids[start:end])
	}
	return batches
}
