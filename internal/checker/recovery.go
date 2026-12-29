package checker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cfhealth"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/Eiyuuzaki/paily-on-nas/internal/scoring"
	"github.com/Eiyuuzaki/paily-on-nas/internal/workerhealth"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

const (
	// checkWorkMaxAttempts follows the fetcher inbox precedent. The one-minute
	// recovery ticker provides retry pacing while strict head order is retained:
	// breaker verdicts must apply in round order, so retries are not reordered.
	checkWorkMaxAttempts = 5
)

// Only the region evidence is not already available in the observation tables.
// Keep it until processing succeeds, not the submitted JSON or any credentials.
type regionEvidence struct {
	Regions    map[uuid.UUID]string
	Sources    map[uuid.UUID]string
	Egress     map[uuid.UUID]string
	CheckedAt  map[uuid.UUID]time.Time
	Identities map[uuid.UUID]RegionIdentity
}

func newWork(id uuid.UUID, at time.Time, results []api.CheckResult, identities map[uuid.UUID]RegionIdentity) (model.CheckWork, error) {
	e := regionEvidence{
		Regions:    make(map[uuid.UUID]string),
		Sources:    make(map[uuid.UUID]string),
		Egress:     collectEgressIPs(results),
		CheckedAt:  make(map[uuid.UUID]time.Time),
		Identities: identities,
	}
	for _, r := range results {
		// All evidence derived from this result (deep, egress GeoIP, inbound
		// GeoIP, and entry_colo) inherits the node's measurement timestamp.
		// applyRegionUpdates uses the submission time only when it is absent.
		e.CheckedAt[r.NodeId] = checkTimestamp(r.CheckedAt, at)
		if d := r.Deep; d != nil && d.Region != nil {
			if region := normalizeRegionValue(*d.Region); region == "" {
				continue
			} else {
				e.Regions[r.NodeId] = region
			}
			e.Sources[r.NodeId] = normalizeRegionSource(d.RegionSource)
		}
	}
	payload, err := json.Marshal(e)
	return model.CheckWork{RunID: id, CreatedAt: at, Payload: payload}, err
}

func (h *Handler) signalWork() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func waitRecovery(ctx context.Context, wake <-chan struct{}, tick <-chan time.Time, failed bool) bool {
	if failed {
		select {
		case <-ctx.Done():
			return false
		case <-tick:
			return true
		}
	}
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		return true
	case <-tick:
		return true
	}
}

// The database is the source of truth. The buffered notification only shortens
// the delay; a restart or a lost notification never loses committed work.
func (h *Handler) StartRecovery(ctx context.Context) {
	h.runDetachedLoop(ctx, "checker-recovery", func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for ctx.Err() == nil {
			more, err := h.processNext(ctx)
			if err != nil && ctx.Err() == nil {
				log.Error().Err(err).Msg("checker: pending round retained for retry")
			}
			if more && err == nil {
				continue
			}
			if !waitRecovery(ctx, h.wake, tick.C, err != nil) {
				return
			}
		}
	})
}

func (h *Handler) processNext(parent context.Context) (more bool, err error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Minute)
	defer cancel()

	var work model.CheckWork
	workFound := false

	// Recover per iteration, not only at the goroutine boundary: later retries
	// must still run after a panic in an optional enrichment provider. A panic
	// after the head was identified is a failed processing attempt and must not
	// bypass the B-L11 dead-letter transition.
	defer func() {
		if p := recover(); p != nil {
			panicErr := fmt.Errorf("round processing panic: %T", p)
			if workFound {
				// F1-7: bookkeeping gets a fresh, bounded lifetime at the
				// moment it starts, so processing cannot consume its timeout
				// or cancel its updates.
				bookCtx, bookCancel := bookkeepingContext(parent)
				defer bookCancel()
				more, err = h.recordFailedAttempt(bookCtx, work, panicErr)
			} else {
				more, err = false, panicErr
			}
		}
	}()

	res := h.db.WithContext(ctx).Where("finished_at IS NULL").Order("created_at, run_id").Limit(1).Find(&work)
	if res.Error != nil || res.RowsAffected == 0 {
		return false, res.Error
	}
	workFound = true
	if work.Attempts >= checkWorkMaxAttempts {
		bookCtx, bookCancel := bookkeepingContext(parent)
		defer bookCancel()
		return h.deadLetterExhausted(bookCtx, work)
	}

	var run model.CheckerRun
	if err := h.db.WithContext(ctx).First(&run, "id = ?", work.RunID).Error; err != nil {
		bookCtx, bookCancel := bookkeepingContext(parent)
		defer bookCancel()
		return h.recordFailedAttempt(bookCtx, work, err)
	}
	if err := h.processRound(ctx, work, run); err != nil {
		bookCtx, bookCancel := bookkeepingContext(parent)
		defer bookCancel()
		return h.recordFailedAttempt(bookCtx, work, fmt.Errorf("run %s: %w", run.ID, err))
	}
	return true, nil
}

// The breaker advances counters; replaying it is not idempotent. Each worker
// now commits independently inside EvaluateRun, and its last_evaluated_run_id
// guard makes replaying already-applied workers a no-op after another worker
// fails (D-01). StartRecovery has one recovery goroutine, so there is no
// concurrent advanceBreaker competing for this checkpoint.
func (h *Handler) advanceBreaker(ctx context.Context, id uuid.UUID) error {
	var work model.CheckWork
	if err := h.db.WithContext(ctx).
		Select("run_id", "breaker_done").
		First(&work, "run_id = ?", id).Error; err != nil {
		return err
	}
	if work.BreakerDone {
		return nil
	}
	if err := workerhealth.EvaluateRun(ctx, h.db, id.String()); err != nil {
		return err
	}
	return h.db.WithContext(ctx).
		Model(&model.CheckWork{}).
		Where("run_id = ? AND breaker_done = ?", id, false).
		Update("breaker_done", true).Error
}

// recordFailedAttempt preserves the failed payload and records the error under
// a compare-and-swap on the attempts value. At the cap, the same update marks
// the row finished so a deterministic poison pill cannot hold the queue head.
func (h *Handler) recordFailedAttempt(ctx context.Context, work model.CheckWork, original error) (bool, error) {
	attempts := work.Attempts + 1
	updates := map[string]any{
		"attempts":   attempts,
		"last_error": original.Error(),
	}
	if attempts >= checkWorkMaxAttempts {
		now := time.Now()
		updates["finished_at"] = &now
		updates["dead_lettered_at"] = &now
	}

	result := h.db.WithContext(ctx).
		Model(&model.CheckWork{}).
		Where("run_id = ? AND finished_at IS NULL AND attempts = ?", work.RunID, work.Attempts).
		Updates(updates)
	if result.Error != nil {
		log.Error().
			Err(result.Error).
			Str("run_id", work.RunID.String()).
			Msg("checker: failed to update round retry state")
		return false, original
	}
	if result.RowsAffected == 0 {
		// F1-7: retain the original failure, including recovered panics,
		// even when another worker already transitioned the retry state.
		log.Warn().
			Err(original).
			Str("run_id", work.RunID.String()).
			Msg("checker: round retry state was already transitioned")
		return true, nil
	}
	if attempts >= checkWorkMaxAttempts {
		log.Error().
			Err(original).
			Str("run_id", work.RunID.String()).
			Int("attempts", attempts).
			Msgf("checker: round dead-lettered after %d attempts", attempts)
		// F1-7: a terminal round must run its tail even if no round follows.
		h.runDeadLetterTail(ctx)
		return true, nil
	}
	return false, original
}

// deadLetterExhausted handles rows left unfinished by an older build or a
// crash between the retry update and its terminal transition.
func (h *Handler) deadLetterExhausted(ctx context.Context, work model.CheckWork) (bool, error) {
	now := time.Now()
	result := h.db.WithContext(ctx).
		Model(&model.CheckWork{}).
		Where("run_id = ? AND finished_at IS NULL AND attempts = ?", work.RunID, work.Attempts).
		Updates(map[string]any{
			"finished_at":      &now,
			"dead_lettered_at": &now,
		})
	if result.Error != nil {
		log.Error().
			Err(result.Error).
			Str("run_id", work.RunID.String()).
			Int("attempts", work.Attempts).
			Msg("checker: failed to dead-letter exhausted round")
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		log.Info().
			Str("run_id", work.RunID.String()).
			Msg("checker: exhausted round was already transitioned")
		return true, nil
	}
	log.Error().
		Str("run_id", work.RunID.String()).
		Int("attempts", work.Attempts).
		Str("last_error", work.LastError).
		Msgf("checker: round dead-lettered after %d attempts", work.Attempts)
	// F1-7: only the successful transition owns these tail effects.
	h.runDeadLetterTail(ctx)
	return true, nil
}

// bookkeepingContext gives failure bookkeeping a fresh, bounded lifetime
// independent of processing or parent cancellation (F1-7).
func bookkeepingContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), 30*time.Second)
}

// runDeadLetterTail preserves normal completion's final enrichment and cache
// rebuild after a successful dead-letter transition (F1-7).
func (h *Handler) runDeadLetterTail(ctx context.Context) {
	defer func() {
		if p := recover(); p != nil {
			log.Error().Interface("panic", p).Msg("checker: dead-letter tail panicked")
		}
	}()
	// CF ownership convergence returns changed rows (audit D-21); assignment
	// and health refresh are local, final enrichment steps, not quota spends.
	// Failure must not replay the completed breaker, alive, region, scoring,
	// or dead-handling phases. Warn and finish; the next round retries
	// convergence before rebuilding distribution.
	if _, err := cfhealth.AssignAccounts(ctx, h.db); err != nil {
		log.Warn().Err(err).Msg("checker: cf account assignment failed; finishing round without it")
	} else if _, err := cfhealth.RefreshAll(ctx, h.db); err != nil {
		log.Warn().Err(err).Msg("checker: cf health refresh failed; finishing round without it")
	}
	if h.cache != nil {
		h.cache.TriggerRebuild(ctx)
	}
}

func (h *Handler) updateProbeClocks(ctx context.Context, runID uuid.UUID, updateProbe, updateDirect bool) error {
	db := h.db.WithContext(ctx)
	if updateProbe {
		if err := db.Exec(`UPDATE nodes AS n SET last_probe_at = d.last
		 FROM (SELECT node_id, max(checked_at) AS last FROM node_initial_checks
		 WHERE check_run_id = ? GROUP BY node_id) d
		 WHERE n.id = d.node_id AND (n.last_probe_at IS NULL OR n.last_probe_at < d.last)`, runID).Error; err != nil {
			return err
		}
	}
	if updateDirect {
		if err := db.Exec(`UPDATE nodes AS n SET last_direct_check_at = d.last
		 FROM (SELECT node_id, max(checked_at) AS last FROM node_deep_checks
		 WHERE check_run_id = ? AND source = 'direct' GROUP BY node_id) d
		 WHERE n.id = d.node_id AND (n.last_direct_check_at IS NULL OR n.last_direct_check_at < d.last)`, runID).Error; err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) processRound(ctx context.Context, work model.CheckWork, run model.CheckerRun) error {
	db := h.db.WithContext(ctx)
	var evidence regionEvidence
	if err := json.Unmarshal(work.Payload, &evidence); err != nil {
		return err
	}
	if !run.CompletedAt.IsZero() {
		for id, at := range evidence.CheckedAt {
			t := at
			// Older outbox rows may contain an unclamped client time; clamp
			// against the submission time before comparing region evidence
			// (audit B2-M1).
			evidence.CheckedAt[id] = checkTimestamp(&t, run.CompletedAt)
		}
	}
	var ids, deep []uuid.UUID
	if err := db.Model(&model.NodeInitialCheck{}).Where("check_run_id = ?", run.ID).Pluck("node_id", &ids).Error; err != nil {
		return err
	}
	if err := db.Model(&model.NodeDeepCheck{}).Where("check_run_id = ? AND source = 'direct'", run.ID).Pluck("node_id", &deep).Error; err != nil {
		return err
	}
	if !work.BreakerDone {
		if err := h.advanceBreaker(ctx, run.ID); err != nil {
			return fmt.Errorf("breaker: %w", err)
		}
	}
	if len(ids) > 0 || len(deep) > 0 {
		// Advance the probe-attempt clock for every node this round actually
		// probed, deep or not: rotation fairness must not keep reading an
		// initial-only node as never-measured (audit 2-4).
		if err := h.updateProbeClocks(ctx, run.ID, len(ids) > 0, len(deep) > 0); err != nil {
			return err
		}
	}
	if err := scoring.RecomputeConfidence(ctx, db); err != nil {
		return err
	}
	limits, err := settings.Limits(ctx, db, map[string]int{"node_alive_check_window_minutes": 240, "node_alive_sparse_hours": 24})
	if err != nil {
		return err
	}
	var dead []uuid.UUID
	if err := db.Transaction(func(tx *gorm.DB) error {
		votes := Handler{db: tx}
		var err error
		dead, err = votes.batchAliveDecision(ctx, ids, run.ID, limits["node_alive_check_window_minutes"], limits["node_alive_sparse_hours"])
		return err
	}); err != nil {
		return err
	}
	enrichRegionFromEgress(ctx, evidence.Egress, evidence.Regions, evidence.Sources)
	enrichRegionGeoIP(ctx, db, ids, evidence.Regions, evidence.Sources)
	if err := h.overrideCFRegionFromEntryColo(ctx, ids, evidence.Regions, evidence.Sources); err != nil {
		return err
	}
	if err := h.applyRegionUpdates(ctx, evidence.Regions, evidence.Sources, evidence.CheckedAt, run.CompletedAt, evidence.Identities); err != nil {
		return err
	}
	if !work.ScoringDone {
		deepSet := make(map[uuid.UUID]struct{}, len(deep))
		for _, id := range deep {
			deepSet[id] = struct{}{}
		}
		if err := retryPersistedScoringFailures(ctx, db, h.scoring, run.CheckerTag, deepSet); err != nil {
			log.Warn().Err(err).Msg("checker: persisted scoring retry failed; continuing round")
		}
		failedIDs := scoreDeepNodes(ctx, h.scoring, deep, run.CheckerTag)
		// Checkpoint the completed scoring stage so a later retry does not
		// recompute scores after dead-source handling fails (audit B2-M2).
		result := db.Model(&model.CheckWork{}).
			Where("run_id = ? AND scoring_done = ?", run.ID, false).
			Updates(map[string]any{
				"scoring_done":       true,
				"scoring_failed_ids": strings.Join(uuidStrings(failedIDs), ","),
			})
		if result.Error != nil {
			return result.Error
		}
		// A zero-row update means another attempt already checkpointed scoring.
		work.ScoringDone = true
		// Only now that this round's checkpoint is durable may the deep
		// IDs come off earlier rounds' failure lists: clearing them in
		// retryPersistedScoringFailures (before scoring) lost the retry
		// record entirely when scoring panicked deterministically or
		// this checkpoint kept failing until dead-letter (R12/A-10).
		// A failure here only leaves a duplicate that a later round
		// retries and clears, so warn and continue.
		if err := clearPersistedScoringFailuresForDeep(ctx, db, run.ID, run.CheckerTag, deepSet); err != nil {
			log.Warn().Err(err).Msg("checker: failed to clear superseded scoring failures; continuing round")
		}
	}
	if err := h.handleDeadNodes(ctx, dead); err != nil {
		return err
	}
	// CF ownership convergence returns changed rows (audit D-21); assignment
	// and health refresh are local, final enrichment steps, not quota spends.
	// Failure must not replay the completed breaker, alive, region, scoring,
	// or dead-handling phases. Warn and finish; the next round retries
	// convergence before rebuilding distribution.
	if _, err := cfhealth.AssignAccounts(ctx, db); err != nil {
		log.Warn().Err(err).Msg("checker: cf account assignment failed; finishing round without it")
	} else if _, err := cfhealth.RefreshAll(ctx, db); err != nil {
		log.Warn().Err(err).Msg("checker: cf health refresh failed; finishing round without it")
	}
	// Nil-guard like runDeadLetterTail and the DistributionSelection
	// caller: production wiring always passes a cache, but a Handler
	// built without one must finish the round, not panic after every
	// other phase has committed (R10).
	if h.cache != nil {
		h.cache.TriggerRebuild(ctx)
	}
	res := db.Model(&model.CheckWork{}).Where("run_id = ? AND finished_at IS NULL", run.ID).Updates(map[string]any{"finished_at": time.Now(), "payload": nil, "last_error": ""})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errors.New("work completion lost ownership")
	}
	log.Info().Str("tag", run.CheckerTag).Str("run_id", run.ID.String()).Dur("elapsed", time.Since(run.CompletedAt)).Msg("checker: processing done")
	return nil
}

type tagScoreUpdater interface {
	ComputeAndUpdateTagScore(context.Context, uuid.UUID, string) error
}

// scoreDeepNodes scores every deep-checked node, retrying each failure
// once immediately. One node's scoring failure (malformed measurement,
// transient DB hiccup) must not wedge the queue head on itself forever:
// the round restarts from the top and would fail on the same node every
// time (audit: 恢复队首阻塞). Nodes that fail twice are returned so the
// caller can persist them for a later retry (B05-02).
func scoreDeepNodes(ctx context.Context, scorer tagScoreUpdater, ids []uuid.UUID, checkerTag string) []uuid.UUID {
	var failed []uuid.UUID
	for _, id := range ids {
		if err := scorer.ComputeAndUpdateTagScore(ctx, id, checkerTag); err != nil {
			log.Warn().Err(err).Str("node_id", id.String()).Msg("checker: tag score update failed; retrying once")
			if retryErr := scorer.ComputeAndUpdateTagScore(ctx, id, checkerTag); retryErr != nil {
				log.Warn().Err(retryErr).Str("node_id", id.String()).Msg("checker: tag score update failed after retry")
				failed = append(failed, id)
			}
		}
	}
	return failed
}

type failedScoringWork struct {
	RunID            uuid.UUID
	CheckerTag       string
	ScoringFailedIDs string
}

// retryPersistedScoringFailures retries node scores that an earlier run
// recorded as failed, under the tag that measured them, and clears the
// ones that now succeed (B05-02).
func retryPersistedScoringFailures(ctx context.Context, db *gorm.DB, scorer tagScoreUpdater, currentTag string, deepIDs map[uuid.UUID]struct{}) error {
	var works []failedScoringWork
	if err := db.WithContext(ctx).Raw(`
		SELECT cw.run_id, cr.checker_tag, cw.scoring_failed_ids
		FROM check_works AS cw
		JOIN checker_runs AS cr ON cr.id = cw.run_id
		WHERE cw.scoring_failed_ids <> ''`).Scan(&works).Error; err != nil {
		return err
	}
	var errs []error
	for _, work := range works {
		// Only the current tag's deep set supersedes that tag's retry record;
		// a foreign tag's failure must be retried now under its own tag or it
		// would be swallowed by the current round's deep list (R14/A3-2).
		skipDeep := deepIDs
		if work.CheckerTag != currentTag {
			skipDeep = nil
		}
		remaining := retryFailedScoreIDs(ctx, scorer, work.CheckerTag, work.ScoringFailedIDs, skipDeep)
		if remaining == work.ScoringFailedIDs {
			continue
		}
		if err := db.Model(&model.CheckWork{}).
			Where("run_id = ? AND scoring_failed_ids = ?", work.RunID, work.ScoringFailedIDs).
			Update("scoring_failed_ids", remaining).Error; err != nil {
			log.Warn().
				Err(err).
				Str("run_id", work.RunID.String()).
				Msg("checker: failed to persist scoring retry result")
			errs = append(errs, err)
			continue
		}
	}
	return errors.Join(errs...)
}

// clearPersistedScoringFailuresForDeep removes the current round's deep
// IDs from earlier rounds' scoring_failed_ids. It runs only after the
// current round's scoring checkpoint commits, so at every instant a
// failed node is recorded on at least one round's list (R12/A-10). The
// current run is excluded: its list, just checkpointed, is the record
// that supersedes the old ones and may itself contain deep IDs.
func clearPersistedScoringFailuresForDeep(ctx context.Context, db *gorm.DB, currentRunID uuid.UUID, currentTag string, deepIDs map[uuid.UUID]struct{}) error {
	if len(deepIDs) == 0 {
		return nil
	}
	var works []failedScoringWork
	if err := db.WithContext(ctx).Raw(`
		SELECT cw.run_id, cr.checker_tag, cw.scoring_failed_ids
		FROM check_works AS cw
		JOIN checker_runs AS cr ON cr.id = cw.run_id
		WHERE cw.scoring_failed_ids <> '' AND cw.run_id <> ?`, currentRunID).Scan(&works).Error; err != nil {
		return err
	}
	var firstErr error
	for _, work := range works {
		// Lists from other tags are not superseded by this round's deep
		// set and must remain for that tag's retry pass (R14/A3-2).
		if work.CheckerTag != currentTag {
			continue
		}
		remaining := removeDeepScoreIDs(work.ScoringFailedIDs, deepIDs)
		if remaining == work.ScoringFailedIDs {
			continue
		}
		if err := db.WithContext(ctx).Model(&model.CheckWork{}).
			Where("run_id = ? AND scoring_failed_ids = ?", work.RunID, work.ScoringFailedIDs).
			Update("scoring_failed_ids", remaining).Error; err != nil {
			log.Warn().
				Err(err).
				Str("run_id", work.RunID.String()).
				Msg("checker: failed to clear superseded scoring failures")
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// removeDeepScoreIDs drops deep-set IDs from an encoded failure list,
// keeping unparseable entries untouched for forensics.
func removeDeepScoreIDs(encoded string, deepIDs map[uuid.UUID]struct{}) string {
	if encoded == "" {
		return ""
	}
	remaining := make([]string, 0)
	for _, rawID := range strings.Split(encoded, ",") {
		rawID = strings.TrimSpace(rawID)
		if rawID == "" {
			continue
		}
		if id, err := uuid.Parse(rawID); err == nil {
			if _, inDeep := deepIDs[id]; inDeep {
				continue
			}
			remaining = append(remaining, id.String())
			continue
		}
		remaining = append(remaining, rawID)
	}
	return strings.Join(remaining, ",")
}

func retryFailedScoreIDs(ctx context.Context, scorer tagScoreUpdater, checkerTag, encoded string, deepIDs map[uuid.UUID]struct{}) string {
	if encoded == "" {
		return ""
	}
	remaining := make([]string, 0)
	for _, rawID := range strings.Split(encoded, ",") {
		rawID = strings.TrimSpace(rawID)
		if rawID == "" {
			continue
		}
		id, err := uuid.Parse(rawID)
		if err != nil {
			remaining = append(remaining, rawID)
			continue
		}
		// The current deep list owns these IDs: the main scoring loop will
		// score them with this run's tag and record any remaining failures.
		// Keep them on the old list until that round's checkpoint commits
		// (clearPersistedScoringFailuresForDeep): dropping them here, before
		// scoring, lost the retry record if scoring or the checkpoint
		// never landed (R12/A-10).
		if _, inDeep := deepIDs[id]; inDeep {
			remaining = append(remaining, id.String())
			continue
		}
		if err := scorer.ComputeAndUpdateTagScore(ctx, id, checkerTag); err != nil {
			log.Warn().Err(err).Str("node_id", id.String()).Msg("checker: persisted tag score retry failed")
			remaining = append(remaining, id.String())
		}
	}
	return strings.Join(remaining, ",")
}

func uuidStrings(ids []uuid.UUID) []string {
	values := make([]string, len(ids))
	for i, id := range ids {
		values[i] = id.String()
	}
	return values
}
