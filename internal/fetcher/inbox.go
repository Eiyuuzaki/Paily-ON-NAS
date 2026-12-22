package fetcher

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

const (
	inboxBackoffCap         = time.Minute
	inboxProcessedRetention = 7 * 24 * time.Hour
	// inboxMaxAttempts bounds retries of one payload: past it the row is
	// terminally failed instead of replaying forever (cross-audit X-inbox).
	inboxMaxAttempts      = 5
	inboxCleanupBatchSize = 500
	// inboxPendingLimit caps unprocessed rows; beyond it PostResults
	// answers 503 so backlog growth is the caller's retry problem, not
	// unbounded memory/DB growth here (verify 9-S05).
	inboxPendingLimit = 5000
	// inboxTombstoneWindow bounds how long a processed row's dedupe key
	// keeps rejecting identical payloads (F1-10): long enough to cover a
	// caller's whole-batch retry after a 503 or a lost response, short
	// enough that a later legitimate fetch — FetchResult carries no
	// timestamp, so a stable source repeats byte-identical payloads —
	// is admitted again.
	inboxTombstoneWindow = 15 * time.Minute
)

var inboxAdmissionMu sync.Mutex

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
	// Rows that exhausted attempts under an older build never reach the
	// terminal transition in processInboxNext; sweep them so they stop
	// holding pending slots and dedupe keys.
	finished := time.Now()
	if err := h.db.WithContext(ctx).Model(&model.FetchInbox{}).
		Where("processed_at IS NULL AND attempts >= ?", inboxMaxAttempts).
		Updates(map[string]any{
			"processed_at": &finished,
			"payload":      []byte{},
			"dedupe_key":   nil,
		}).Error; err != nil && ctx.Err() == nil {
		log.Error().Err(err).Msg("fetcher: failed to sweep exhausted inbox items")
	}

	// Batched delete: the first run against a long-lived database must not
	// issue one unbounded DELETE (cross-audit X-inbox).
	cutoff := time.Now().Add(-inboxProcessedRetention)
	for ctx.Err() == nil {
		batch := h.db.WithContext(ctx).Model(&model.FetchInbox{}).
			Select("id").
			Where("processed_at IS NOT NULL AND processed_at < ?", cutoff).
			Order("processed_at, id").
			Limit(inboxCleanupBatchSize)
		result := h.db.WithContext(ctx).
			Where("id IN (?)", batch).
			Delete(&model.FetchInbox{})
		if result.Error != nil {
			if ctx.Err() == nil {
				log.Error().Err(result.Error).Msg("fetcher: failed to clean processed inbox items")
			}
			return
		}
		if result.RowsAffected < inboxCleanupBatchSize {
			return
		}
	}
}

func inboxProcessedUpdates(finished time.Time) map[string]any {
	return map[string]any{
		"processed_at": &finished,
		"payload":      []byte{},
		// F1-10: dedupe_key is deliberately retained as a time-bounded
		// tombstone so a whole-batch retry cannot ingest the same
		// payload twice; admission retires it after the window.
		// A row that eventually succeeds must not keep reporting its old
		// failure (cross-audit X-inbox).
		"last_error": "",
	}
}

// processInboxNext processes at most one pending inbox row. Returns true when
// a row was consumed (more may remain), false when the inbox is empty.
func (h *Handler) processInboxNext(ctx context.Context) (bool, error) {
	var row model.FetchInbox
	now := time.Now()
	err := h.db.WithContext(ctx).
		Where("processed_at IS NULL AND attempts < ? AND next_attempt_at <= ?", inboxMaxAttempts, now).
		// Rank all pending rows before the due-time filter above selects a
		// candidate: only each source's head is eligible, so a delayed retry
		// blocks later snapshots from that source but no other source. Legacy
		// rows have no source identity and drain first as one prefix. The
		// NOT EXISTS form avoids PostgreSQL-only FILTER syntax and works on
		// both supported dialects.
		Where(`id IN (
			SELECT id FROM (
				SELECT id, source_id,
					ROW_NUMBER() OVER (
						PARTITION BY source_id
						ORDER BY queue_position, created_at, id
					) AS pos
				FROM fetch_inbox
				WHERE processed_at IS NULL
			) heads
			WHERE pos = 1 AND (
				source_id IS NULL OR NOT EXISTS (
					SELECT 1 FROM fetch_inbox legacy
					WHERE legacy.processed_at IS NULL AND legacy.source_id IS NULL
				)
			)
		)`).
		Order("queue_position, created_at, id").Limit(1).Take(&row).Error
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
		// The row is terminally consumed; returning the decode error
		// would make the worker log a retry and stop draining until
		// the next tick even though nothing is left to retry (R11).
		log.Error().Err(err).Str("fetch_inbox_id", row.ID.String()).
			Msg("fetcher: invalid inbox item marked processed")
		return true, nil
	}

	if err := h.processOne(ctx, row.ID, r); err != nil {
		attempts := row.Attempts + 1
		backoff := time.Duration(attempts) * 15 * time.Second
		if backoff > inboxBackoffCap {
			backoff = inboxBackoffCap
		}
		updates := map[string]any{
			"attempts":   attempts,
			"last_error": err.Error(),
			// Backoff counts from the failure, not from when the row
			// was picked: a slow processOne would otherwise eat the
			// whole delay before the retry is even scheduled (R11).
			"next_attempt_at": time.Now().Add(backoff),
		}
		if attempts >= inboxMaxAttempts {
			// Terminal failure: keep attempts/last_error for inspection,
			// but release the pending slot and the dedupe key so the same
			// payload can be submitted afresh later.
			finished := time.Now()
			updates["processed_at"] = &finished
			updates["payload"] = []byte{}
			updates["dedupe_key"] = nil
		}
		// Guard on the attempts value this worker read: a concurrent
		// transition (processed or retried) must not be overwritten.
		result := h.db.WithContext(ctx).Model(&model.FetchInbox{}).
			Where("id = ? AND processed_at IS NULL AND attempts = ?", row.ID, row.Attempts).
			Updates(updates)
		if result.Error == nil && result.RowsAffected > 0 && attempts >= inboxMaxAttempts {
			log.Error().Err(err).
				Str("fetch_inbox_id", row.ID.String()).
				Int("attempts", attempts).
				Msg("fetcher: inbox item failed permanently")
		}
		updateErr := result.Error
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
