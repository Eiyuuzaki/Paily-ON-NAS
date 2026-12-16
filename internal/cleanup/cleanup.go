// Package cleanup runs a periodic goroutine that prunes expired history records
// from the database according to the configurable *_history_days settings.
package cleanup

import (
	"context"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

const deleteBatchSize = 5000

// Start launches a background goroutine that deletes expired history rows.
// It runs immediately once on startup, then on the configured interval.
// The goroutine exits when ctx is cancelled.
// RebuildTrigger invalidates the in-memory node cache after rows change so a
// distribution request cannot serve a node that cleanup just deleted.
type RebuildTrigger interface {
	TriggerRebuild(context.Context)
}

func Start(ctx context.Context, db *gorm.DB, rebuild RebuildTrigger) {
	go run(ctx, db, rebuild)
}

func run(ctx context.Context, db *gorm.DB, rebuild RebuildTrigger) {
	for ctx.Err() == nil {
		interval, err := doCleanup(ctx, db, rebuild)
		if err != nil {
			log.Error().Err(err).Msg("cleanup: settings unavailable; skipping this pass")
			interval = 30 * time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func doCleanup(ctx context.Context, db *gorm.DB, rebuild RebuildTrigger) (time.Duration, error) {
	// Read all windows before the first deletion. A partial snapshot could
	// prune records still required to establish whether a source is dead.
	limits, err := settings.Limits(ctx, db, map[string]int{
		"cleanup_interval_minutes": 30, "fetch_history_window_days": 7, "fetch_dead_window_days": 7,
		"check_run_history_days": 7, "node_dead_window_days": 4, "node_never_alive_retention_days": 3,
		"node_never_alive_min_checks": 5, "node_dead_retention_days": 7,
		"node_exhausted_archive_hours": 48, "node_exhausted_min_checks": 20,
	})
	if err != nil {
		return 0, err
	}
	interval := time.Duration(limits["cleanup_interval_minutes"]) * time.Minute
	if interval <= 0 {
		log.Warn().Msg("cleanup: non-positive interval in config, falling back to 30m")
		interval = 30 * time.Minute
	}
	now := time.Now()

	// ── Source fetch history ──────────────────────────────────────────────
	fetchWindowDays := limits["fetch_history_window_days"]
	fetchDeadDays := limits["fetch_dead_window_days"]
	effectiveFetchDays := maxInt(fetchWindowDays, fetchDeadDays) + 1
	fetchCutoff := now.AddDate(0, 0, -effectiveFetchDays)

	if fetchWindowDays > 0 {
		if rows, err := deleteOldUintRows[model.SourceFetchHistory](ctx, db, "fetched_at", fetchCutoff); err != nil {
			log.Warn().Err(err).Msg("cleanup: delete fetch history failed")
		} else if rows > 0 {
			log.Info().Int64("rows", rows).Msg("cleanup: pruned source_fetch_histories")
		}
	}

	// ── Checker runs (cascades to initial + deep checks) ──────────────────
	// Retention must cover the node-dead evaluation window so the dead-source
	// evaluator never sees incomplete history. Add one day as safety buffer.
	runHistoryDays := limits["check_run_history_days"]
	nodeDeadDays := limits["node_dead_window_days"]
	if runHistoryDays > 0 {
		effectiveRunDays := maxInt(runHistoryDays, nodeDeadDays) + 1
		runCutoff := now.AddDate(0, 0, -effectiveRunDays)

		if rows, err := deleteOldUintRows[model.NodeInitialCheck](ctx, db, "checked_at", runCutoff); err != nil {
			log.Warn().Err(err).Msg("cleanup: delete node_initial_checks failed")
		} else if rows > 0 {
			log.Info().Int64("rows", rows).Msg("cleanup: pruned node_initial_checks")
		}

		if rows, err := deleteOldUintRows[model.NodeDeepCheck](ctx, db, "checked_at", runCutoff); err != nil {
			log.Warn().Err(err).Msg("cleanup: delete node_deep_checks failed")
		} else if rows > 0 {
			log.Info().Int64("rows", rows).Msg("cleanup: pruned node_deep_checks")
		}

		if rows, err := deleteOldCheckerRuns(ctx, db, runCutoff); err != nil {
			log.Warn().Err(err).Msg("cleanup: delete checker_runs failed")
		} else if rows > 0 {
			log.Info().Int64("rows", rows).Msg("cleanup: pruned checker_runs")
		}
	}

	// ── Never-alive nodes ─────────────────────────────────────────────
	// The ingress gate (internal/node.gateIncoming) stops new junk from
	// entering, but the pool still holds whatever slipped in beforehand.
	// A node that has never once passed a check within the retention
	// window is dead weight: free-list entries either work when first
	// seen or they never do (observed: 95% of dead nodes never succeeded).
	neverAliveDays := limits["node_never_alive_retention_days"]
	if neverAliveDays > 0 {
		archived, err := archiveNeverAliveNodes(ctx, db, now.AddDate(0, 0, -neverAliveDays))
		if err != nil {
			log.Warn().Err(err).Msg("cleanup: archive never-alive nodes failed")
		} else if archived > 0 {
			log.Info().Int64("rows", archived).Int("older_than_days", neverAliveDays).Msg("cleanup: archived never-alive nodes")
			if rebuild != nil {
				rebuild.TriggerRebuild(ctx)
			}
		}
	}

	// ── Never-alive by evidence, not by age ──────────────────────────
	// The age-based rule above waits three days, which is the wrong clock for a
	// node that is being probed every round: measured 2026-11-22, the pool held
	// 864 dead nodes that had already been probed five or more times and never
	// once succeeded, each costing a 6-second timeout per attempt. Waiting for
	// their creation date to age out retired nothing while they kept spending
	// the probe budget.
	//
	// The floor is a count, not a duration, so retirement only ever happens to a
	// node that was actually given chances. It is deliberately the same rule as
	// the ingress gate in spirit: free-list entries either work when first seen
	// or they never do.
	neverAliveMinChecks := limits["node_never_alive_min_checks"]
	if neverAliveMinChecks > 0 {
		archived, err := archiveNeverAliveByChecks(ctx, db, neverAliveMinChecks)
		if err != nil {
			log.Warn().Err(err).Msg("cleanup: archive never-alive-by-checks failed")
		} else if archived > 0 {
			log.Info().Int64("rows", archived).Int("min_checks", neverAliveMinChecks).
				Msg("cleanup: archived never-alive nodes by check count")
			if rebuild != nil {
				rebuild.TriggerRebuild(ctx)
			}
		}
	}

	// ── Was-alive-but-dead retention ─────────────────────────────────
	// The never-alive rule above only retires nodes that never succeeded
	// once. Nodes that DID pass a check and then died stay in the pool
	// forever (kept for revival), which let a vmess/http backlog accumulate
	// (2026-11-15: 316 dead vmess + 1341 blank-region dead). A node whose
	// last successful check is older than the retention window has had
	// ~84 probe opportunities at the default cadence — if it is still
	// dead, archive it. New nodes are unaffected: they have no success on
	// record and remain under the never-alive proof window instead.
	deadRetentionDays := limits["node_dead_retention_days"]
	if deadRetentionDays > 0 {
		deadCutoff := now.AddDate(0, 0, -deadRetentionDays)
		archived, err := archiveStaleDeadNodes(ctx, db, deadCutoff)
		if err != nil {
			log.Warn().Err(err).Msg("cleanup: archive stale-dead nodes failed")
		} else if archived > 0 {
			log.Info().Int64("rows", archived).Int("retention_days", deadRetentionDays).Msg("cleanup: archived stale-dead nodes")
			if rebuild != nil {
				rebuild.TriggerRebuild(ctx)
			}
		}
	}
	// Exhausted nodes: once worked, then stopped succeeding across many attempts.
	// Rotation already drove the probe cost to about one a day, so this is table
	// hygiene rather than probe budget; the row is kept either way so the unique
	// hash still blocks re-ingestion. The check-count floor separates a genuine
	// failure from a node that has simply not been probed enough yet, and the
	// success-exists guard keeps this rule disjoint from the never-alive one.
	exhaustedHours := limits["node_exhausted_archive_hours"]
	exhaustedMinChecks := limits["node_exhausted_min_checks"]
	if exhaustedHours > 0 && exhaustedMinChecks > 0 {
		exhaustedCutoff := now.Add(-time.Duration(exhaustedHours) * time.Hour)
		n, err := archiveExhaustedNodes(ctx, db, exhaustedCutoff, exhaustedMinChecks)
		if err != nil {
			log.Warn().Err(err).Msg("cleanup: archive exhausted nodes failed")
		} else if n > 0 {
			log.Info().Int64("rows", n).Int("no_success_hours", exhaustedHours).
				Int("min_checks", exhaustedMinChecks).Msg("cleanup: archived exhausted nodes")
			if rebuild != nil {
				rebuild.TriggerRebuild(ctx)
			}
		}
	}

	// ── Time-of-day health aggregation ─────────────────────────────
	// Pre-aggregate per-hour alive rates (7-day window) so the
	// distribution hot path never aggregates node_initial_checks.
	if err := refreshTimeHealth(ctx, db); err != nil {
		log.Warn().Err(err).Msg("cleanup: refresh time health failed")
	}
	return interval, nil
}

// refreshTimeHealth recomputes node_time_health from the last 7 days of
// initial checks, bucketed by the UTC hour of checked_at. Full refresh:
// small table (nodes x 24) and correctness beats incrementality here.
func refreshTimeHealth(ctx context.Context, db *gorm.DB) error {
	var rows []struct {
		NodeID     uuid.UUID
		Hour       int
		AliveCount int64
		TotalCount int64
	}
	err := db.WithContext(ctx).Table("node_initial_checks").
		Select("node_id, EXTRACT(hour FROM checked_at AT TIME ZONE 'UTC')::int AS hour, "+
			"COUNT(*) FILTER (WHERE latency_ms >= 0) AS alive_count, COUNT(*) AS total_count").
		Where("checked_at > ?", time.Now().AddDate(0, 0, -7)).
		Group("node_id, hour").
		Scan(&rows).Error
	if err != nil {
		return err
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("DELETE FROM node_time_health").Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		now := time.Now()
		recs := make([]model.NodeTimeHealth, 0, len(rows))
		for _, r := range rows {
			recs = append(recs, model.NodeTimeHealth{NodeID: r.NodeID, Hour: r.Hour,
				AliveCount: int(r.AliveCount), TotalCount: int(r.TotalCount), UpdatedAt: now})
		}
		return tx.CreateInBatches(recs, 1000).Error
	})
}

func deleteOldUintRows[T any](ctx context.Context, db *gorm.DB, timeColumn string, cutoff time.Time) (int64, error) {
	var total int64
	for {
		var ids []uint
		q := db.WithContext(ctx).Model(new(T))
		switch any(new(T)).(type) {
		case *model.NodeInitialCheck, *model.NodeDeepCheck:
			q = q.Where("check_run_id NOT IN (SELECT run_id FROM check_works WHERE finished_at IS NULL)")
		}
		if err := q.Where(timeColumn+" < ?", cutoff).
			Order("id ASC").
			Limit(deleteBatchSize).
			Pluck("id", &ids).Error; err != nil {
			return total, err
		}
		if len(ids) == 0 {
			return total, nil
		}
		res := db.WithContext(ctx).Where("id IN ?", ids).Delete(new(T))
		if res.Error != nil {
			return total, res.Error
		}
		total += res.RowsAffected
		if len(ids) < deleteBatchSize {
			return total, nil
		}
	}
}

func deleteOldCheckerRuns(ctx context.Context, db *gorm.DB, cutoff time.Time) (int64, error) {
	var total int64
	for {
		var ids []string
		if err := db.WithContext(ctx).
			Model(&model.CheckerRun{}).
			Where("completed_at < ? AND id NOT IN (SELECT run_id FROM check_works WHERE finished_at IS NULL)", cutoff).
			Order("completed_at ASC").
			Limit(deleteBatchSize).
			Pluck("id", &ids).Error; err != nil {
			return total, err
		}
		if len(ids) == 0 {
			return total, nil
		}
		var removed int64
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("run_id IN ? AND finished_at IS NOT NULL", ids).Delete(&model.CheckWork{}).Error; err != nil {
				return err
			}
			res := tx.Where("id IN ?", ids).Delete(&model.CheckerRun{})
			removed = res.RowsAffected
			return res.Error
		})
		if err != nil {
			return total, err
		}
		total += removed
		if len(ids) < deleteBatchSize {
			return total, nil
		}
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// probeEvidenceWindow is how far back a check must exist for a node to count as
// judged. Rotation schedules a dead node after at most 24 hours, so a
// window comfortably wider than that separates "measured and
// found dead" from "we stopped looking".
const probeEvidenceWindow = 48 * time.Hour

func probeCutoff(now time.Time) time.Time { return now.Add(-probeEvidenceWindow) }

// archiveNeverAliveNodes retires nodes created before cutoff that have no
// successful initial check on record. Rows are kept rather than deleted so the
// unique hash index keeps blocking re-ingestion: free sources republish the same
// dead endpoints every round, and a hard delete would only recycle them.
func archiveNeverAliveNodes(ctx context.Context, db *gorm.DB, cutoff time.Time) (int64, error) {
	// Silence is not evidence: a node can only be retired on checks actually
	// made about it. Without this, an account whose quota is spent stops being
	// probed, its nodes then look like they have "never succeeded recently",
	// and retirement would turn a temporary account outage into permanent loss.
	query := "UPDATE nodes SET archived_at = NOW() WHERE id IN (" +
		"SELECT id FROM nodes n WHERE n.alive = false AND n.archived_at IS NULL" +
		" AND n.created_at < ? AND NOT EXISTS (SELECT 1 FROM node_initial_checks c" +
		" WHERE c.node_id = n.id AND c.latency_ms <> -1)" +
		" AND EXISTS (SELECT 1 FROM node_initial_checks p WHERE p.node_id = n.id" +
		" AND p.checked_at > ?) LIMIT ?)"
	var total int64
	for {
		res := db.WithContext(ctx).Exec(query, cutoff, probeCutoff(time.Now()), deleteBatchSize)
		if res.Error != nil {
			return total, res.Error
		}
		total += res.RowsAffected
		if res.RowsAffected < deleteBatchSize {
			return total, nil
		}
	}
}

// archiveNeverAliveByChecks retires dead nodes that never succeeded once, however
// long ago they were created, as soon as they have been probed minChecks times.
//
// It is the count-based sibling of archiveNeverAliveNodes: same "never succeeded"
// predicate, but it stops waiting for the creation date to age out, because a
// node that is being probed is already costing the budget that rule was trying
// to protect — the age clock only delays the saving.
//
// The recent-probe guard is not optional. A node whose CF account is out of
// quota is never probed, so it accumulates no fresh evidence; retiring it on
// that silence would convert a temporary account outage into permanent loss.
func archiveNeverAliveByChecks(ctx context.Context, db *gorm.DB, minChecks int) (int64, error) {
	query := "UPDATE nodes SET archived_at = NOW() WHERE id IN (" +
		"SELECT n.id FROM nodes n WHERE n.alive = false AND n.archived_at IS NULL" +
		" AND NOT EXISTS (SELECT 1 FROM node_initial_checks c" +
		"  WHERE c.node_id = n.id AND c.latency_ms <> -1)" +
		" AND (SELECT count(*) FROM node_initial_checks c2 WHERE c2.node_id = n.id) >= ?" +
		" AND EXISTS (SELECT 1 FROM node_initial_checks p WHERE p.node_id = n.id" +
		"  AND p.checked_at > ?) LIMIT ?)"
	var total int64
	for {
		res := db.WithContext(ctx).Exec(query, minChecks, probeCutoff(time.Now()), deleteBatchSize)
		if res.Error != nil {
			return total, res.Error
		}
		total += res.RowsAffected
		if res.RowsAffected < deleteBatchSize {
			return total, nil
		}
	}
}

// archiveExhaustedNodes retires dead nodes that have been probed enough times
// to be judged and still have not succeeded within the cutoff. Unlike
// archiveStaleDeadNodes it demands a minimum number of checks, so a node added
// moments ago cannot be retired before it was ever given a fair chance, and the
// success-exists guard keeps it disjoint from archiveNeverAliveNodes.
func archiveExhaustedNodes(ctx context.Context, db *gorm.DB, cutoff time.Time, minChecks int) (int64, error) {
	query := "UPDATE nodes SET archived_at = NOW() WHERE id IN (" +
		"SELECT n.id FROM nodes n WHERE n.alive = false AND n.archived_at IS NULL" +
		" AND (SELECT count(*) FROM node_initial_checks c WHERE c.node_id = n.id) >= ?" +
		" AND EXISTS (SELECT 1 FROM node_initial_checks c2 WHERE c2.node_id = n.id AND c2.latency_ms >= 0)" +
		" AND NOT EXISTS (SELECT 1 FROM node_initial_checks c3 WHERE c3.node_id = n.id" +
		" AND c3.latency_ms >= 0 AND c3.checked_at > ?)" +
		// Same rule as the never-alive pass: only retire what was actually
		// measured. An account out of quota is not probed, so its nodes carry no
		// fresh evidence and must not be retired on the absence of it.
		" AND EXISTS (SELECT 1 FROM node_initial_checks p WHERE p.node_id = n.id" +
		" AND p.checked_at > ?) LIMIT ?)"
	var total int64
	for {
		res := db.WithContext(ctx).Exec(query, minChecks, cutoff, probeCutoff(time.Now()), deleteBatchSize)
		if res.Error != nil {
			return total, res.Error
		}
		total += res.RowsAffected
		if res.RowsAffected < deleteBatchSize {
			return total, nil
		}
	}
}

// archiveStaleDeadNodes retires currently-dead nodes whose most recent
// successful check is older than the cutoff. Rows are kept (not deleted) so
// the unique hash index keeps blocking re-ingestion of the same dead
// endpoint by free sources, same contract as archiveNeverAliveNodes.
func archiveStaleDeadNodes(ctx context.Context, db *gorm.DB, cutoff time.Time) (int64, error) {
	query := "UPDATE nodes SET archived_at = NOW() WHERE id IN (" +
		"SELECT n.id FROM nodes n WHERE n.alive = false AND n.archived_at IS NULL" +
		" AND EXISTS (SELECT 1 FROM node_initial_checks c0 WHERE c0.node_id = n.id AND c0.latency_ms <> -1)" +
		" AND NOT EXISTS (SELECT 1 FROM node_initial_checks c WHERE c.node_id = n.id AND c.latency_ms <> -1 AND c.checked_at > ?) LIMIT ?)"
	var total int64
	for {
		res := db.WithContext(ctx).Exec(query, cutoff, deleteBatchSize)
		if res.Error != nil {
			return total, res.Error
		}
		total += res.RowsAffected
		if res.RowsAffected < deleteBatchSize {
			return total, nil
		}
	}
}
