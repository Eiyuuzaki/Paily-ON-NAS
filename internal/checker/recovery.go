package checker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"gorm.io/gorm/clause"
)

// Only the region evidence is not already available in the observation tables.
// Keep it until processing succeeds, not the submitted JSON or any credentials.
type regionEvidence struct {
	Regions   map[uuid.UUID]string
	Sources   map[uuid.UUID]string
	Egress    map[uuid.UUID]string
	CheckedAt map[uuid.UUID]time.Time
}

func newWork(id uuid.UUID, at time.Time, results []api.CheckResult) (model.CheckWork, error) {
	e := regionEvidence{
		Regions:   make(map[uuid.UUID]string),
		Sources:   make(map[uuid.UUID]string),
		Egress:    collectEgressIPs(results),
		CheckedAt: make(map[uuid.UUID]time.Time),
	}
	for _, r := range results {
		if d := r.Deep; d != nil && d.Region != nil {
			if region := normalizeRegionValue(*d.Region); region == "" {
				continue
			} else {
				e.Regions[r.NodeId] = region
			}
			e.Sources[r.NodeId] = normalizeRegionSource(d.RegionSource)
			// Carry the measurement time: without it a late submission of an
			// older round can overwrite a newer region (audit 2-2). The wire
			// format carries one checked_at per result, deep included.
			checkedAt := at
			if r.CheckedAt != nil {
				checkedAt = *r.CheckedAt
			}
			e.CheckedAt[r.NodeId] = checkedAt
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

// The database is the source of truth. The buffered notification only shortens
// the delay; a restart or a lost notification never loses committed work.
func (h *Handler) StartRecovery(ctx context.Context) {
	h.runDetached("checker-recovery", func() {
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
			select {
			case <-ctx.Done():
				return
			case <-h.wake:
			case <-tick.C:
			}
		}
	})
}

func (h *Handler) processNext(parent context.Context) (more bool, err error) {
	// Recover per iteration, not only at the goroutine boundary: later retries
	// must still run after a panic in an optional enrichment provider.
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("round processing panic: %T", p)
		}
	}()
	ctx, cancel := context.WithTimeout(parent, 30*time.Minute)
	defer cancel()
	var work model.CheckWork
	res := h.db.WithContext(ctx).Where("finished_at IS NULL").Order("created_at, run_id").Limit(1).Find(&work)
	if res.Error != nil || res.RowsAffected == 0 {
		return false, res.Error
	}
	var run model.CheckerRun
	if err := h.db.WithContext(ctx).First(&run, "id = ?", work.RunID).Error; err != nil {
		return false, err
	}
	if err := h.processRound(ctx, work, run); err != nil {
		return false, fmt.Errorf("run %s: %w", run.ID, err)
	}
	return true, nil
}

// The breaker advances counters; replaying it is not idempotent. Commit the
// transition and its checkpoint together. Remaining operations derive absolute
// values from the observation tables and can safely be repeated.
func (h *Handler) advanceBreaker(ctx context.Context, id uuid.UUID) error {
	return h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var work model.CheckWork
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("run_id", "breaker_done").First(&work, "run_id = ?", id).Error; err != nil {
			return err
		}
		if work.BreakerDone {
			return nil
		}
		if err := workerhealth.EvaluateRun(ctx, tx, id.String()); err != nil {
			return err
		}
		return tx.Model(&work).Update("breaker_done", true).Error
	})
}

func (h *Handler) processRound(ctx context.Context, work model.CheckWork, run model.CheckerRun) error {
	db := h.db.WithContext(ctx)
	var evidence regionEvidence
	if err := json.Unmarshal(work.Payload, &evidence); err != nil {
		return err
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
	if len(ids) > 0 {
		// Advance the probe-attempt clock for every node this round actually
		// probed, deep or not: rotation fairness must not keep reading an
		// initial-only node as never-measured (audit 2-4).
		if err := db.Exec(`UPDATE nodes n SET last_probe_at = d.last
		 FROM (SELECT node_id, max(checked_at) AS last FROM node_initial_checks
		 WHERE check_run_id = ? GROUP BY node_id) d
		 WHERE n.id = d.node_id AND (n.last_probe_at IS NULL OR n.last_probe_at < d.last)`, run.ID).Error; err != nil {
			return err
		}
	}
	if len(deep) > 0 {
		if err := db.Exec(`UPDATE nodes n SET last_direct_check_at = d.last
		 FROM (SELECT node_id, max(checked_at) AS last FROM node_deep_checks
		 WHERE check_run_id = ? AND source = 'direct' GROUP BY node_id) d
		 WHERE n.id = d.node_id AND (n.last_direct_check_at IS NULL OR n.last_direct_check_at < d.last)`, run.ID).Error; err != nil {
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
	if err := h.applyRegionUpdates(ctx, evidence.Regions, evidence.Sources, evidence.CheckedAt, run.CompletedAt); err != nil {
		return err
	}
	for _, id := range deep {
		if err := h.scoring.ComputeAndUpdateTagScore(ctx, id, run.CheckerTag); err != nil {
			// One node's scoring failure (malformed measurement, transient DB
			// hiccup) must not wedge the queue head on itself forever: the round
			// restarts from the top and would fail on the same node every time
			// (audit: 恢复队首阻塞). Log it, keep going.
			log.Warn().Err(err).Str("node_id", id.String()).Msg("checker: tag score update failed; node skipped this round")
			continue
		}
	}
	if err := h.handleDeadNodes(ctx, dead); err != nil {
		return err
	}
	// CF account assignment and health refresh spend Worker quota and are the
	// last enrichment steps. A persistent failure here (quota exhausted) must
	// not wedge the queue head: the essential phases — breaker, alive decision,
	// region, scoring, dead handling — have already run, and re-running the
	// round would re-apply non-idempotent scoring. Log loudly and finish.
	if _, err := cfhealth.AssignAccounts(ctx, db); err != nil {
		log.Warn().Err(err).Msg("checker: cf account assignment failed; finishing round without it")
	} else if _, err := cfhealth.RefreshAll(ctx, db); err != nil {
		log.Warn().Err(err).Msg("checker: cf health refresh failed; finishing round without it")
	}
	h.cache.TriggerRebuild(ctx)
	res := db.Model(&model.CheckWork{}).Where("run_id = ? AND finished_at IS NULL", run.ID).Updates(map[string]any{"finished_at": time.Now(), "payload": nil})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errors.New("work completion lost ownership")
	}
	log.Info().Str("tag", run.CheckerTag).Str("run_id", run.ID.String()).Dur("elapsed", time.Since(run.CompletedAt)).Msg("checker: processing done")
	return nil
}
