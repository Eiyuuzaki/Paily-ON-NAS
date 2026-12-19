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

const inboxBackoffCap = time.Minute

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
		h.db.WithContext(ctx).Model(&model.FetchInbox{}).Where("id = ?", row.ID).
			Updates(map[string]any{"processed_at": &finished, "last_error": err.Error(), "payload": nil})
		return true, err
	}

	if err := h.processOne(ctx, r); err != nil {
		attempts := row.Attempts + 1
		backoff := time.Duration(attempts) * 15 * time.Second
		if backoff > inboxBackoffCap {
			backoff = inboxBackoffCap
		}
		h.db.WithContext(ctx).Model(&model.FetchInbox{}).Where("id = ?", row.ID).
			Updates(map[string]any{"attempts": attempts, "last_error": err.Error(), "next_attempt_at": now.Add(backoff)})
		return true, err
	}

	finished := time.Now()
	if err := h.db.WithContext(ctx).Model(&model.FetchInbox{}).Where("id = ?", row.ID).
		Updates(map[string]any{"processed_at": &finished, "payload": nil}).Error; err != nil {
		return true, err
	}
	// The processed result changed what should be distributed: rebuild the
	// snapshot (the trigger debounces internally).
	if h.rebuild != nil {
		h.rebuild.TriggerRebuild(ctx)
	}
	return true, nil
}
