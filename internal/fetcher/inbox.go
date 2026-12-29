package fetcher

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"sync"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/google/uuid"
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
	inboxRenewTimeout    = 10 * time.Second
)

var (
	// inboxLeaseDuration comfortably exceeds one bounded processOne run;
	// the heartbeat keeps slow runs leased. Package vars so tests can shorten
	// lease and renewal interval without sleeping for minutes.
	inboxLeaseDuration = 5 * time.Minute
	inboxRenewInterval = 30 * time.Second

	errInboxLeaseLost = errors.New("inbox lease lost")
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
	h.runDetachedLoop(ctx, "fetcher-inbox", func() {
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for ctx.Err() == nil {
			h.cleanupProcessedInbox(ctx)
			h.drainInbox(ctx)
			select {
			case <-ctx.Done():
				return
			case <-h.inboxWake:
			case <-tick.C:
			}
		}
	})
}

// drainInbox keeps draining while processInboxNext reports more work, even
// when one row failed: failed rows are backed off via next_attempt_at, so
// other sources do not wait for the next 10s tick. A short context-aware
// pause bounds spinning if a failure could not persist its backoff.
func (h *Handler) drainInbox(ctx context.Context) {
	for ctx.Err() == nil {
		more, err := h.processInboxNext(ctx)
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("fetcher: inbox item retained for retry")
		}
		if !more || ctx.Err() != nil {
			return
		}
		if err != nil {
			runtime.Gosched()
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
}

func (h *Handler) cleanupProcessedInbox(ctx context.Context) {
	// Rows that exhausted attempts under an older build never reach the
	// terminal transition in processInboxNext; sweep them so they stop
	// holding pending slots and dedupe keys.
	finished := time.Now()
	if err := h.db.WithContext(ctx).Model(&model.FetchInbox{}).
		Where("processed_at IS NULL AND attempts >= ?", inboxMaxAttempts).
		Updates(map[string]any{
			"processed_at":     &finished,
			"payload":          []byte{},
			"dedupe_key":       nil,
			"processing_owner": "",
			"processing_until": nil,
		}).Error; err != nil && ctx.Err() == nil {
		log.Error().Err(err).Msg("fetcher: failed to sweep exhausted inbox items")
	}

	// Batched delete: the first run against a long-lived database must not
	// issue one unbounded DELETE (cross-audit X-inbox).
	cutoff := time.Now().Add(-inboxProcessedRetention)
	processed := dbtime.Column(h.db, "processed_at")
	for ctx.Err() == nil {
		batch := h.db.WithContext(ctx).Model(&model.FetchInbox{}).
			Select("id").
			Where("processed_at IS NOT NULL AND "+processed+" < ?", dbtime.Value(h.db, cutoff)).
			Order(processed + ", id").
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
		"last_error":       "",
		"processing_owner": "",
		"processing_until": nil,
	}
}

func (h *Handler) runProcessOne(ctx context.Context, inboxID uuid.UUID, owner string, r api.FetchResult) error {
	if h.processOneFn != nil {
		return h.processOneFn(ctx, inboxID, r)
	}
	return h.processOne(ctx, inboxID, owner, r)
}

// runWithInboxHeartbeat runs fn under a child context renewed until fn
// finishes. A failed renewal (lost lease or DB error, fail-closed) cancels the
// child context so in-flight SQL aborts; the goroutine is joined before return.
func (h *Handler) runWithInboxHeartbeat(ctx context.Context, id uuid.UUID, owner string, fn func(context.Context) error) (err error, lostLease bool) {
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		// A panicking heartbeat must fail closed like a lost lease, not
		// crash the process or leave fn running unleased (reaudit5 M1).
		if safe.Call("fetcher-inbox-heartbeat", func() {
			ticker := time.NewTicker(inboxRenewInterval)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-workCtx.Done():
					return
				case <-ticker.C:
					renewCtx, cancelRenew := context.WithTimeout(context.WithoutCancel(workCtx), inboxRenewTimeout)
					renewed, renewErr := h.renewInboxClaim(renewCtx, id, owner)
					cancelRenew()
					if renewErr != nil || !renewed {
						lostLease = true
						cancel()
						return
					}
				}
			}
		}) {
			lostLease = true
			cancel()
		}
	}()

	err = fn(workCtx)
	close(stop)
	<-done
	return err, lostLease
}

// Use the same due/lease predicates for both the candidate read and CAS.
func (h *Handler) claimableInbox(ctx context.Context, now time.Time) *gorm.DB {
	at := dbtime.Value(h.db, now)
	return h.db.WithContext(ctx).Model(&model.FetchInbox{}).
		Where("processed_at IS NULL AND attempts < ?", inboxMaxAttempts).
		Where(dbtime.Column(h.db, "next_attempt_at")+" <= ?", at).
		Where("(processing_until IS NULL OR "+dbtime.Column(h.db, "processing_until")+" <= ?)", at)
}

func (h *Handler) ownedInbox(ctx context.Context, id uuid.UUID, owner string, now time.Time) *gorm.DB {
	return h.db.WithContext(ctx).Model(&model.FetchInbox{}).
		Where("id = ? AND processed_at IS NULL AND processing_owner = ?", id, owner).
		Where(dbtime.Column(h.db, "processing_until")+" > ?", dbtime.Value(h.db, now))
}

// claimInboxNext atomically claims one due, unleased candidate with a fresh
// owner token via a conditional UPDATE CAS. Concurrent claimants that pick
// the same candidate cannot both win the CAS.
func (h *Handler) claimInboxNext(ctx context.Context) (model.FetchInbox, string, bool, error) {
	for attempt := 0; attempt < 4; attempt++ {
		var row model.FetchInbox
		err := h.claimableInbox(ctx, time.Now()).
			// Rank all pending rows (including currently leased heads) so a
			// leased head never lets a later same-source row overtake it.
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
			return model.FetchInbox{}, "", false, nil
		}
		if err != nil {
			return model.FetchInbox{}, "", false, err
		}

		leaseOwner := uuid.NewString()
		// A competing worker can schedule a retry and release its lease
		// between our SELECT and UPDATE. Only claim the still-due attempt
		// we selected. On a mismatch re-read the head and its retry state.
		claimAt := time.Now()
		until := claimAt.Add(inboxLeaseDuration)
		claim := h.claimableInbox(ctx, claimAt).
			Where("id = ? AND attempts = ?", row.ID, row.Attempts).
			Updates(map[string]any{
				"processing_owner": leaseOwner,
				"processing_until": until,
			})
		if claim.Error != nil {
			return model.FetchInbox{}, "", false, claim.Error
		}
		if claim.RowsAffected == 1 {
			return row, leaseOwner, true, nil
		}
	}
	return model.FetchInbox{}, "", false, nil
}

// renewInboxClaim verifies we still hold a live claim before side effects and
// extends the lease so slow-but-bounded work is not taken over mid-flight.
func (h *Handler) renewInboxClaim(ctx context.Context, id uuid.UUID, owner string) (bool, error) {
	now := time.Now()
	result := h.ownedInbox(ctx, id, owner, now).
		Update("processing_until", now.Add(inboxLeaseDuration))
	return result.RowsAffected == 1, result.Error
}

// processInboxNext processes at most one pending inbox row. Returns true when
// work was claimed (more may remain), false when no claimable row is available.
func (h *Handler) processInboxNext(ctx context.Context) (bool, error) {
	row, owner, claimed, err := h.claimInboxNext(ctx)
	if err != nil {
		return false, err
	}
	if !claimed {
		// A concurrent claimant may still be holding work; report more only
		// when a claim was attempted so callers do not spin on contention.
		return false, nil
	}

	var r api.FetchResult
	if err := json.Unmarshal(row.Payload, &r); err != nil {
		finished := time.Now()
		result := h.ownedInbox(ctx, row.ID, owner, finished).
			Updates(map[string]any{
				"processed_at":     &finished,
				"last_error":       err.Error(),
				"payload":          []byte{},
				"dedupe_key":       nil,
				"processing_owner": "",
				"processing_until": nil,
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
				Msg("fetcher: lost inbox claim before marking invalid item")
			return true, nil
		}
		log.Error().Err(err).Str("fetch_inbox_id", row.ID.String()).
			Msg("fetcher: invalid inbox item marked processed")
		return true, nil
	}

	renewed, renewErr := h.renewInboxClaim(ctx, row.ID, owner)
	if renewErr != nil {
		return true, renewErr
	}
	if !renewed {
		log.Info().Str("fetch_inbox_id", row.ID.String()).
			Msg("fetcher: inbox claim lost before processing")
		return true, nil
	}

	workErr, lostLease := h.runWithInboxHeartbeat(ctx, row.ID, owner, func(workCtx context.Context) error {
		return h.runProcessOne(workCtx, row.ID, owner, r)
	})
	if lostLease || errors.Is(workErr, errInboxLeaseLost) {
		// Lease expired or was taken over mid-flight: the new owner (or a
		// future claimant after lease expiry) owns the row state now.
		log.Info().Str("fetch_inbox_id", row.ID.String()).
			Msg("fetcher: inbox lease lost during processing; skipping completion write")
		return true, nil
	}
	if workErr != nil {
		attempts := row.Attempts + 1
		backoff := time.Duration(attempts) * 15 * time.Second
		if backoff > inboxBackoffCap {
			backoff = inboxBackoffCap
		}
		updates := map[string]any{
			"attempts":         attempts,
			"last_error":       workErr.Error(),
			"next_attempt_at":  time.Now().Add(backoff),
			"processing_owner": "",
			"processing_until": nil,
		}
		if attempts >= inboxMaxAttempts {
			finished := time.Now()
			updates["processed_at"] = &finished
			updates["payload"] = []byte{}
			updates["dedupe_key"] = nil
		}
		// Only the current claim owner with an unexpired lease may record a
		// failure/backoff; otherwise this update is a no-op.
		now := time.Now()
		result := h.ownedInbox(ctx, row.ID, owner, now).
			Where("attempts = ?", row.Attempts).
			Updates(updates)
		if result.Error == nil && result.RowsAffected > 0 && attempts >= inboxMaxAttempts {
			log.Error().Err(workErr).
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
		return true, workErr
	}

	finished := time.Now()
	result := h.ownedInbox(ctx, row.ID, owner, finished).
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
			Msg("fetcher: lost inbox ownership before completion; not marking processed")
		return true, nil
	}

	// Trigger the rebuild only when this claim holder completed the transition.
	if h.rebuild != nil {
		h.rebuild.TriggerRebuild(ctx)
	}
	return true, nil
}
