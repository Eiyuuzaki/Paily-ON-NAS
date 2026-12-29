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
)

// CheckFetchDead evaluates fetch dead logic ① for a subscribe-type source.
// It is a pure read — no DB writes, no side effects.
//
// Path A — date-window-based failure:
//
//	windowStart = now - fetch_dead_window_days
//	IF oldest fetch record predates windowStart (window is fully covered)
//	AND every record within [windowStart, now] failed → dead
//
// Path B — expiry / silent-fail:
//
//	current content is old enough (observation start <= now - window) AND
//	(no history at all OR latest fetched_at <= now - window) → dead
//
// Returns true if the source should be marked dead.
func CheckFetchDead(ctx context.Context, db *gorm.DB, sourceID uuid.UUID) (bool, error) {
	var src model.Source
	if err := db.WithContext(ctx).First(&src, "id = ?", sourceID).Error; err != nil {
		return false, err
	}

	// Only subscribe sources are fetched.
	if src.Type != "subscribe" {
		return false, nil
	}
	if src.Status == "dead" || src.IgnoreDead {
		return false, nil
	}

	limits, err := settings.Limits(ctx, db, map[string]int{"fetch_dead_window_days": 7})
	if err != nil {
		return false, err
	}
	if limits["fetch_dead_window_days"] == 0 {
		return false, nil // disabled, not an observation window starting now
	}
	windowDur := time.Duration(limits["fetch_dead_window_days"]) * 24 * time.Hour
	now := time.Now()
	windowStart := now.Add(-windowDur)

	// A replacement starts a new observation window. Older history remains
	// queryable in the log but cannot establish coverage for this version.
	fetched := dbtime.Column(db, "fetched_at")
	history := db.WithContext(ctx).Where("source_id = ?", sourceID)
	if start := src.ContentChangedAt; start != nil {
		if start.After(windowStart) {
			return false, nil
		}
		history = history.Where(fetched+" >= ?", dbtime.Value(db, *start))
	}
	history = history.Session(&gorm.Session{})

	// Find the oldest fetch record to verify window coverage.
	var oldest model.SourceFetchHistory
	oldestErr := history.
		Order(fetched + " ASC").
		First(&oldest).Error
	if oldestErr != nil && !errors.Is(oldestErr, gorm.ErrRecordNotFound) {
		return false, oldestErr
	}

	// Find the latest fetch record for Path B.
	var latest model.SourceFetchHistory
	latestErr := history.
		Order(fetched + " DESC").
		First(&latest).Error
	if latestErr != nil && !errors.Is(latestErr, gorm.ErrRecordNotFound) {
		return false, latestErr
	}

	// Path A: oldest record predates windowStart → at least window_days of history exist.
	// Evaluate all records within [windowStart, now]; if every one failed → dead.
	if oldestErr == nil && oldest.FetchedAt.Before(windowStart) {
		var windowCount int64
		window := history.Model(&model.SourceFetchHistory{}).
			Where(fetched+" BETWEEN ? AND ?", dbtime.Value(db, windowStart), dbtime.Value(db, now)).Session(&gorm.Session{})
		if err := window.
			Count(&windowCount).Error; err != nil {
			return false, err
		}
		if windowCount > 0 {
			var successRow model.SourceFetchHistory
			err := window.
				Select("id").
				Where("success = ?", true).
				Take(&successRow).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return false, err
			}
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return true, nil
			}
		}
	}

	// Path B: expiry / silent-fail check.
	if src.CreatedAt.After(windowStart) {
		// Source is too new to be condemned by Path B.
		return false, nil
	}
	if errors.Is(latestErr, gorm.ErrRecordNotFound) {
		// Old source, never fetched.
		return true, nil
	}
	if !latest.FetchedAt.After(windowStart) {
		// Old source, last fetch was too long ago.
		return true, nil
	}

	return false, nil
}
