package fetcher

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

const (
	inboxBackoffCap         = time.Minute
	inboxProcessedRetention = 7 * 24 * time.Hour
)

// signalInbox wakes the inbox worker (non-blocking; the ticker is the fallback).
func (h *Handler) signalInbox() {
	if h.inboxWake == nil {
		return
	}
	select {
	case h.inboxWake <- struct{}{}:
	default:
	}
}

// StartInbox runs the fetch-result inbox worker: every row is a result the
// HTTP handler already acknowledged (200). The queue is the database, so a
// restart resumes from the rows — nothing accepted is lost (round 4 P0-4).
func (h *Handler) StartInbox(ctx context.Context) {
	if h.db == nil {
		return
	}
	h.runDetached("fetcher-inbox", func() {
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for ctx.Err() == nil {
			h.cleanupProcessedInbox(ctx)
			for ctx.Err() == nil {
				more, err := h.processInboxNext(ctx)
				if err != nil && ctx.Err() == nil {
					log.Error().Err(err).Msg("fetcher: inbox item retained for retry")
				}
				if err != nil || !more {
					break
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-h.inboxWake:
			case <-tick.C:
			}
		}
	})
}

func (h *Handler) cleanupProcessedInbox(ctx context.Context) {
	cutoff := time.Now().Add(-inboxProcessedRetention)
	if err := h.db.WithContext(ctx).
		Where("processed_at IS NOT NULL AND processed_at < ?", cutoff).
		Delete(&model.FetchInbox{}).Error; err != nil && ctx.Err() == nil {
		log.Error().Err(err).Msg("fetcher: failed to clean processed inbox items")
	}
}

func inboxProcessedUpdates(finished time.Time) map[string]any {
	return map[string]any{
		"processed_at": &finished,
		"payload":      []byte{},
		"dedupe_key":   nil,
	}
}

// processInboxNext processes at most one pending inbox row. Returns true when
// a row was consumed (more may remain), false when the inbox is empty.
func (h *Handler) processInboxNext(ctx context.Context) (bool, error) {
	var row model.FetchInbox
	now := time.Now()
	err := h.db.WithContext(ctx).
		Where("processed_at IS NULL AND next_attempt_at <= ?", now).
		Order("created_at, id").Limit(1).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	var r api.FetchResult
	if err := json.Unmarshal(row.Payload, &r); err != nil {
		// A payload that cannot decode will never succeed: mark the row done
		// with the error recorded instead of retrying forever.
		finished := time.Now()
		result := h.db.WithContext(ctx).Model(&model.FetchInbox{}).
			Where("id = ? AND processed_at IS NULL", row.ID).
			Updates(map[string]any{
				"processed_at": &finished,
				"last_error":   err.Error(),
				"payload":      []byte{},
				"dedupe_key":   nil,
			})
		if result.Error != nil {
			log.Error().
				Err(result.Error).
				Str("fetch_inbox_id", row.ID.String()).
				Msg("fetcher: failed to mark invalid inbox item processed")
			return true, result.Error
		}
		if result.RowsAffected == 0 {
			log.Info().Str("fetch_inbox_id", row.ID.String()).
				Msg("fetcher: invalid inbox item was already processed")
			return true, nil
		}
		return true, err
	}

	if err := h.processOne(ctx, row.ID, r); err != nil {
		attempts := row.Attempts + 1
		backoff := time.Duration(attempts) * 15 * time.Second
		if backoff > inboxBackoffCap {
			backoff = inboxBackoffCap
		}
		updateErr := h.db.WithContext(ctx).Model(&model.FetchInbox{}).Where("id = ?", row.ID).
			Updates(map[string]any{"attempts": attempts, "last_error": err.Error(), "next_attempt_at": now.Add(backoff)}).Error
		if updateErr != nil {
			log.Error().
				Err(updateErr).
				Str("fetch_inbox_id", row.ID.String()).
				Msg("fetcher: failed to update inbox retry state")
		}
		return true, err
	}

	finished := time.Now()
	result := h.db.WithContext(ctx).Model(&model.FetchInbox{}).
		Where("id = ? AND processed_at IS NULL", row.ID).
		Updates(inboxProcessedUpdates(finished))
	if result.Error != nil {
		log.Error().
			Err(result.Error).
			Str("fetch_inbox_id", row.ID.String()).
			Msg("fetcher: failed to mark inbox item processed")
		return true, result.Error
	}
	if result.RowsAffected == 0 {
		log.Info().Str("fetch_inbox_id", row.ID.String()).
			Msg("fetcher: inbox item was already processed")
		return true, nil
	}

	// Trigger the rebuild only when this worker performed the state transition.
	if h.rebuild != nil {
		h.rebuild.TriggerRebuild(ctx)
	}
	return true, nil
}
