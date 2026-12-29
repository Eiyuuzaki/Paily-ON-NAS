// Package cleanup runs a periodic goroutine that prunes expired history records
// from the database according to the configurable *_history_days settings.
package cleanup

import (
	"context"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/Eiyuuzaki/paily-on-nas/internal/scoring"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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

func Start(ctx context.Context, db *gorm.DB, rebuild RebuildTrigger, scorer *scoring.Service) {
	// safe.GoLoop, not a bare goroutine: a panic in any cleanup pass must
	// neither crash the process nor silently end periodic pruning
	// (reaudit5 concurrency M1/M2).
	safe.GoLoop(ctx, "cleanup", func() { run(ctx, db, rebuild, scorer) })
}

func run(ctx context.Context, db *gorm.DB, rebuild RebuildTrigger, scorer *scoring.Service) {
	for ctx.Err() == nil {
		interval, err := doCleanup(ctx, db, rebuild, scorer)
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

func doCleanup(ctx context.Context, db *gorm.DB, rebuild RebuildTrigger, scorer *scoring.Service) (time.Duration, error) {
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
	now := time.Now().UTC()
	// changed accumulates committed archive work across passes: a pass
	// that archives some batches then fails still changed the pool, and
	// the rebuild trigger must not be lost with its error (audit 10-4).
	changed := false

	// Stamp the non-prunable ever-succeeded marker BEFORE any history
	// pruning below can delete the success rows it is derived from
	// (R11 B-2). If stamping fails, this pass must neither prune check
	// history nor run the never-alive archives: both would act on
	// "no success row" evidence that may only be missing because the
	// marker was never written.
	everSucceededStamped := true
	if err := stampEverSucceeded(ctx, db); err != nil {
		everSucceededStamped = false
		log.Warn().Err(err).Msg("cleanup: stamp ever-succeeded failed; skipping check-history pruning and never-alive archive this pass")
	}

	// ── Source fetch history ──────────────────────────────────────────────
	fetchWindowDays := limits["fetch_history_window_days"]
	fetchDeadDays := limits["fetch_dead_window_days"]
	if fetchDeadDays > 0 {
		svc := source.NewService(db, node.NewService(db))
		n, err := svc.SweepSilentSubscriptions(ctx, now, fetchDeadDays)
		if n > 0 {
			changed = true
			log.Info().Int("count", n).Msg("cleanup: retired silent subscriptions")
		}
		if err != nil {
			log.Warn().Err(err).Msg("cleanup: silent subscription check deferred")
		}
	}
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
	// Retention must cover EVERY consumer of check history, not just the
	// node-dead window (B10#1): the fixed 7-day time-health aggregation,
	// the stale-dead retention, the never-alive age window and the
	// exhausted archive horizon all read these rows, and pruning a success
	// record early makes an ever-succeeded node look never-alive. The
	// derived retention is the largest consumer window plus one day.
	runHistoryDays := limits["check_run_history_days"]
	nodeDeadDays := limits["node_dead_window_days"]
	if runHistoryDays > 0 && everSucceededStamped {
		effectiveRunDays := max(
			runHistoryDays, nodeDeadDays, 7,
			limits["node_dead_retention_days"], limits["node_never_alive_retention_days"],
			(limits["node_exhausted_archive_hours"]+23)/24,
			int((probeEvidenceWindow+24*time.Hour-1)/(24*time.Hour)),
		) + 1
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
	if neverAliveDays > 0 && everSucceededStamped {
		archived, err := archiveNeverAliveNodes(ctx, db, now.AddDate(0, 0, -neverAliveDays))
		if err != nil {
			log.Warn().Err(err).Msg("cleanup: archive never-alive nodes failed")
		}
		if archived > 0 {
			changed = true
			log.Info().Int64("rows", archived).Int("older_than_days", neverAliveDays).Msg("cleanup: archived never-alive nodes")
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
	if neverAliveMinChecks > 0 && everSucceededStamped {
		archived, err := archiveNeverAliveByChecks(ctx, db, neverAliveMinChecks)
		if err != nil {
			log.Warn().Err(err).Msg("cleanup: archive never-alive-by-checks failed")
		}
		if archived > 0 {
			changed = true
			log.Info().Int64("rows", archived).Int("min_checks", neverAliveMinChecks).
				Msg("cleanup: archived never-alive nodes by check count")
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
		}
		if archived > 0 {
			changed = true
			log.Info().Int64("rows", archived).Int("retention_days", deadRetentionDays).Msg("cleanup: archived stale-dead nodes")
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
		}
		if n > 0 {
			changed = true
			log.Info().Int64("rows", n).Int("no_success_hours", exhaustedHours).
				Int("min_checks", exhaustedMinChecks).Msg("cleanup: archived exhausted nodes")
		}
	}

	// ── Orphan tag scores ────────────────────────────────────────────
	// A node_tag_scores row is evidence only while a direct record backs
	// it (audit 4-3). Refresh/recompute only visit tags that still have
	// records, so rows orphaned by retention pruning above — or left by
	// the pre-4-3 unconditional upsert — would otherwise press the node
	// AVG down forever with no path that deletes them (cross-review P2-9).
	if scorer == nil {
		log.Warn().Msg("cleanup: scoring service unavailable; skipping orphan tag-score prune")
	} else if pruned, err := pruneOrphanTagScores(ctx, db, scorer); err != nil {
		// Batches commit independently now (L5): a later batch failing
		// does not roll back earlier prunes, so changed must still be
		// recorded or the rebuild trigger is lost.
		if pruned > 0 {
			changed = true
		}
		log.Warn().Err(err).Int64("rows", pruned).Msg("cleanup: prune orphan tag scores failed")
	} else if pruned > 0 {
		changed = true
		log.Info().Int64("rows", pruned).Msg("cleanup: pruned orphan tag scores")
	}

	if changed && rebuild != nil {
		rebuild.TriggerRebuild(ctx)
	}

	// ── Time-of-day health aggregation ─────────────────────────────
	// Pre-aggregate per-hour alive rates (7-day window) so the
	// distribution hot path never aggregates node_initial_checks.
	if err := refreshTimeHealth(ctx, db); err != nil {
		log.Warn().Err(err).Msg("cleanup: refresh time health failed")
	}
	return interval, nil
}

// orphanPruneBatchSize bounds one prune transaction's node locks. The
// previous shape locked every affected node (5000-row batches accumulating
// in ONE transaction) until the whole prune committed, queueing node
// writes behind it for the duration (reaudit5 concurrency L5).
const orphanPruneBatchSize = 1000

// pruneOrphanTagScores removes tag scores that no longer have a direct check.
// Each batch is its own transaction: locks are released between batches, and
// a failed batch leaves earlier batches committed (the caller treats a
// partial count as changed). The anti-join is re-run inside each batch
// transaction after locking, so the initial scan being outside any
// transaction cannot delete evidence that landed meanwhile.
func pruneOrphanTagScores(ctx context.Context, db *gorm.DB, scorer *scoring.Service) (int64, error) {
	var affectedNodeIDs []uuid.UUID
	if err := db.WithContext(ctx).Raw(`
		SELECT DISTINCT s.node_id
		FROM node_tag_scores s
		LEFT JOIN node_deep_checks d
			ON d.node_id = s.node_id
			AND d.checker_tag = s.checker_tag
			AND d.source = 'direct'
		WHERE d.node_id IS NULL
		ORDER BY s.node_id`).Scan(&affectedNodeIDs).Error; err != nil {
		return 0, err
	}
	var pruned int64
	for _, nodeIDBatch := range chunkUUIDs(affectedNodeIDs, orphanPruneBatchSize) {
		var batchPruned int64
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// Scoring locks nodes before writing tag scores. Cleanup uses the
			// same order so prune and scoring cannot form a lock cycle (C-L14).
			lock := tx
			if tx.Dialector.Name() == "postgres" {
				lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			var lockedNodes []model.Node
			if err := lock.Select("id").
				Where("id IN ?", nodeIDBatch).
				Order("id ASC").
				Find(&lockedNodes).Error; err != nil {
				return err
			}
			if len(lockedNodes) == 0 {
				return nil
			}

			lockedNodeIDs := make([]uuid.UUID, 0, len(lockedNodes))
			for _, node := range lockedNodes {
				lockedNodeIDs = append(lockedNodeIDs, node.ID)
			}

			// Direct checks do not take the node lock. Re-run the anti-join
			// after locking so checks committed after the initial scan survive (C-M1).
			type orphanPair struct {
				NodeID     uuid.UUID `gorm:"column:node_id"`
				CheckerTag string    `gorm:"column:checker_tag"`
			}
			var orphanPairs []orphanPair
			if err := tx.Raw(`
				SELECT DISTINCT s.node_id, s.checker_tag
				FROM node_tag_scores s
				LEFT JOIN node_deep_checks d
					ON d.node_id = s.node_id
					AND d.checker_tag = s.checker_tag
					AND d.source = 'direct'
				WHERE d.node_id IS NULL
					AND s.node_id IN ?
				ORDER BY s.node_id, s.checker_tag`, lockedNodeIDs).Scan(&orphanPairs).Error; err != nil {
				return err
			}
			if len(orphanPairs) == 0 {
				return nil
			}

			result := tx.Exec(`
				DELETE FROM node_tag_scores
				WHERE (node_id, checker_tag) IN (
					SELECT s.node_id, s.checker_tag
					FROM node_tag_scores s
					LEFT JOIN node_deep_checks d
						ON d.node_id = s.node_id
						AND d.checker_tag = s.checker_tag
						AND d.source = 'direct'
					WHERE d.node_id IS NULL
						AND s.node_id IN ?
				)`, lockedNodeIDs)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 0 {
				return nil
			}
			batchPruned = result.RowsAffected

			// Rechecked pairs identify nodes whose aggregates may have changed.
			// Recompute in this transaction so scores match the remaining evidence (C-L14).
			recomputeIDs := make([]uuid.UUID, 0, len(orphanPairs))
			seen := make(map[uuid.UUID]struct{}, len(orphanPairs))
			for _, pair := range orphanPairs {
				if _, ok := seen[pair.NodeID]; ok {
					continue
				}
				seen[pair.NodeID] = struct{}{}
				recomputeIDs = append(recomputeIDs, pair.NodeID)
			}
			return scorer.RecomputeNodeAggregates(ctx, tx, recomputeIDs)
		})
		if err != nil {
			return pruned, err
		}
		pruned += batchPruned
	}
	return pruned, nil
}

// refreshTimeHealth recomputes node_time_health from the last 7 days of
// initial checks, bucketed by the UTC hour of checked_at. Full refresh:
// small table (nodes x 24) and correctness beats incrementality here.
func refreshTimeHealth(ctx context.Context, db *gorm.DB) error {
	checked := dbtime.Column(db, "checked_at")
	hourExpr := "EXTRACT(hour FROM checked_at AT TIME ZONE 'UTC')::int"
	if db.Dialector.Name() == "sqlite" {
		// Use the normalized hour without rounding 59.999999s into the next one.
		hourExpr = "CAST(substr(" + checked + ", 12, 2) AS INTEGER)"
	}
	var rows []struct {
		NodeID     uuid.UUID
		Hour       int
		AliveCount int64
		TotalCount int64
	}
	err := db.WithContext(ctx).Table("node_initial_checks").
		Select("node_id, "+hourExpr+" AS hour, "+
			"COUNT(*) FILTER (WHERE latency_ms >= 0) AS alive_count, COUNT(*) AS total_count").
		Where(checked+" > ?", dbtime.Value(db, time.Now().UTC().AddDate(0, 0, -7))).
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
		// The aggregation above ran outside this transaction: a node
		// deleted since then must not get its summary re-inserted as an
		// orphan (F13). Re-check parent existence here, locking parents
		// FOR KEY SHARE on PostgreSQL (ordered by id) so a concurrent
		// delete either commits first and the row is filtered out, or
		// waits and then deletes the summary we just wrote. KEY SHARE
		// conflicts with deletion's FOR UPDATE but not with ordinary
		// node UPDATEs, so holding it for every aggregated node no
		// longer queues the whole write path behind this refresh
		// (reaudit5 concurrency L5; FOR SHARE did). SQLite serializes
		// writers, so the in-transaction check alone is enough there.
		ids := make([]uuid.UUID, 0, len(rows))
		seen := make(map[uuid.UUID]struct{}, len(rows))
		for _, r := range rows {
			if _, ok := seen[r.NodeID]; !ok {
				seen[r.NodeID] = struct{}{}
				ids = append(ids, r.NodeID)
			}
		}
		existing := make(map[uuid.UUID]struct{}, len(ids))
		for start := 0; start < len(ids); start += 5000 {
			end := min(start+5000, len(ids))
			q := tx.Table("nodes").Select("id").Where("id IN ?", ids[start:end]).Order("id")
			if tx.Dialector.Name() == "postgres" {
				q = q.Clauses(clause.Locking{Strength: "KEY SHARE"})
			}
			var found []uuid.UUID
			if err := q.Pluck("id", &found).Error; err != nil {
				return err
			}
			for _, id := range found {
				existing[id] = struct{}{}
			}
		}
		now := time.Now().UTC()
		recs := make([]model.NodeTimeHealth, 0, len(rows))
		for _, r := range rows {
			if _, ok := existing[r.NodeID]; !ok {
				continue
			}
			recs = append(recs, model.NodeTimeHealth{NodeID: r.NodeID, Hour: r.Hour,
				AliveCount: int(r.AliveCount), TotalCount: int(r.TotalCount), UpdatedAt: now})
		}
		if len(recs) == 0 {
			return nil
		}
		return tx.CreateInBatches(recs, 1000).Error
	})
}

func deleteOldUintRows[T any](ctx context.Context, db *gorm.DB, timeColumn string, cutoff time.Time) (int64, error) {
	cutoff = cutoff.UTC()
	var total int64
	for {
		var ids []uint
		q := db.WithContext(ctx).Model(new(T))
		switch any(new(T)).(type) {
		case *model.NodeInitialCheck, *model.NodeDeepCheck:
			q = q.Where("check_run_id NOT IN (SELECT run_id FROM check_works WHERE finished_at IS NULL OR dead_lettered_at IS NOT NULL)")
		}
		if err := q.Where(dbtime.Column(db, timeColumn)+" < ?", dbtime.Value(db, cutoff)).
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
	completed := dbtime.Column(db, "completed_at")
	for {
		var ids []string
		if err := db.WithContext(ctx).
			Model(&model.CheckerRun{}).
			Where(completed+" < ?", dbtime.Value(db, cutoff)).
			Where("id NOT IN (SELECT run_id FROM check_works WHERE finished_at IS NULL OR dead_lettered_at IS NOT NULL)").
			Order(completed+" ASC").
			Limit(deleteBatchSize).
			Pluck("id", &ids).Error; err != nil {
			return total, err
		}
		if len(ids) == 0 {
			return total, nil
		}

		var removed int64
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// Dead-letter rows retain evidence for investigation and manual recovery,
			// so they are kept indefinitely; the attempts limit keeps their count bounded.
			if err := tx.Where("run_id IN ? AND finished_at IS NOT NULL AND dead_lettered_at IS NULL", ids).
				Delete(&model.CheckWork{}).Error; err != nil {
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

// chunkUUIDs bounds each query's bind parameters to avoid dialect limits.
func chunkUUIDs(ids []uuid.UUID, size int) [][]uuid.UUID {
	if len(ids) == 0 {
		return nil
	}
	if size <= 0 {
		return [][]uuid.UUID{ids}
	}

	chunks := make([][]uuid.UUID, 0, (len(ids)+size-1)/size)
	for start := 0; start < len(ids); start += size {
		end := start + size
		if end > len(ids) {
			end = len(ids)
		}
		chunks = append(chunks, ids[start:end])
	}
	return chunks
}

// probeEvidenceWindow is how far back a check must exist for a node to count as
// judged. Rotation schedules a dead node after at most 24 hours, so a
// window comfortably wider than that separates "measured and
// found dead" from "we stopped looking".
const probeEvidenceWindow = 48 * time.Hour

func probeCutoff(now time.Time) time.Time { return now.Add(-probeEvidenceWindow) }

// stampEverSucceeded persists the ever-succeeded marker (and the newest
// observed success time) onto nodes, derived from the check rows that
// still exist. It runs at the top of every cleanup pass, before history
// pruning: a success row lives at least the derived retention window
// (8+ days) while cleanup runs every interval, so every success is
// stamped long before its row can be pruned. alive=true also stamps —
// a currently-alive node has by definition passed a check, even if that
// row was already pruned before this marker existed. Successes pruned
// before the marker shipped, on nodes no longer alive, cannot be
// reconstructed; those rows keep the old "no success on record"
// reading until they succeed again.
//
// The success predicate (latency_ms <> -1) matches the never-alive
// archive queries exactly, so the marker and the row-based guard can
// never disagree about what counts as a success.
func stampEverSucceeded(ctx context.Context, db *gorm.DB) error {
	// Keyset pages with id-ordered pre-locking (reaudit5 concurrency
	// L4/L5): the previous two whole-table UPDATEs took row locks in
	// scan order over the entire pool in single statements.
	checked := dbtime.Column(db, "c.checked_at")
	last := dbtime.Column(db, "nodes.last_success_at")
	var lastID string
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		pageSQL := "SELECT id FROM nodes"
		var pageArgs []any
		if lastID != "" {
			pageSQL += " WHERE id > ?"
			pageArgs = append(pageArgs, lastID)
		}
		pageSQL += " ORDER BY id LIMIT ?"
		pageArgs = append(pageArgs, deleteBatchSize)
		var ids []string
		if err := db.WithContext(ctx).Raw(pageSQL, pageArgs...).Scan(&ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		lastID = ids[len(ids)-1]
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := lockNodesOrdered(tx, ids); err != nil {
				return err
			}
			if err := tx.Exec(
				"UPDATE nodes SET ever_succeeded = true"+
					" WHERE ever_succeeded = false AND id IN ?"+
					" AND (alive = true OR EXISTS (SELECT 1 FROM node_initial_checks c"+
					" WHERE c.node_id = nodes.id AND c.latency_ms <> -1))",
				ids,
			).Error; err != nil {
				return err
			}
			// last_success_at only moves forward: once the newest success row is
			// pruned, MAX over surviving rows would regress it.
			return tx.Exec(
				"UPDATE nodes SET last_success_at = ("+
					"SELECT MAX("+checked+") FROM node_initial_checks c"+
					" WHERE c.node_id = nodes.id AND c.latency_ms <> -1)"+
					" WHERE id IN ? AND EXISTS (SELECT 1 FROM node_initial_checks c"+
					" WHERE c.node_id = nodes.id AND c.latency_ms <> -1"+
					" AND (nodes.last_success_at IS NULL OR "+checked+" > "+last+"))",
				ids,
			).Error
		})
		if err != nil {
			return err
		}
		if len(ids) < deleteBatchSize {
			return nil
		}
	}
}

// lockNodesOrdered pre-locks node rows in id order inside tx (PostgreSQL
// only; SQLite serializes writers). A bulk UPDATE's own lock order follows
// its scan plan, which can invert against the id-ordered multi-statement
// paths (alive votes, prune, convergence) and deadlock; holding the rows
// first, in the shared order, removes the cycle (reaudit5 concurrency L4).
// FOR NO KEY UPDATE, not FOR UPDATE (cross-review M5): these passes only
// rewrite non-key columns (archived_at, ever_succeeded, last_success_at),
// so the weaker lock still conflicts with deletion's FOR UPDATE and with
// other writers, but no longer blocks KEY SHARE holders — FK child
// inserts (initial/deep checks) for a whole 5000-row page behind cleanup.
func lockNodesOrdered(tx *gorm.DB, ids []string) error {
	if tx.Dialector.Name() != "postgres" || len(ids) == 0 {
		return nil
	}
	var locked []string
	return tx.Raw("SELECT id FROM nodes WHERE id IN ? ORDER BY id FOR NO KEY UPDATE", ids).
		Scan(&locked).Error
}

// archiveNeverAliveNodes retires nodes created before cutoff that have no
// successful initial check on record. Rows are kept rather than deleted so the
// unique hash index keeps blocking re-ingestion: free sources republish the same
// dead endpoints every round, and a hard delete would only recycle them.
// archiveCandidatePages walks dead unarchived candidate node IDs in keyset pages
// of deleteBatchSize, then evaluates each rule's aggregate/history predicates on
// just that page's IDs and runs one batch UPDATE per page. lastID always advances
// to the page's last candidate ID regardless of how many rows the UPDATE touched,
// so pages with zero matches still terminate and never re-scan earlier IDs.
func archiveCandidatePages(ctx context.Context, db *gorm.DB, updateSQL string, args func(now, freshCutoff time.Time, ids []string) []any) (int64, error) {
	var total int64
	var lastID string
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		pageSQL := "SELECT n.id FROM nodes n WHERE n.alive = false AND n.archived_at IS NULL"
		var pageArgs []any
		if lastID != "" {
			pageSQL += " AND n.id > ?"
			pageArgs = append(pageArgs, lastID)
		}
		pageSQL += " ORDER BY n.id LIMIT ?"
		pageArgs = append(pageArgs, deleteBatchSize)
		var ids []string
		if err := db.WithContext(ctx).Raw(pageSQL, pageArgs...).Scan(&ids).Error; err != nil {
			return total, err
		}
		if len(ids) == 0 {
			return total, nil
		}
		lastID = ids[len(ids)-1]
		now := time.Now().UTC()
		var affected int64
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := lockNodesOrdered(tx, ids); err != nil {
				return err
			}
			res := tx.Exec(updateSQL, args(now, probeCutoff(now), ids)...)
			affected = res.RowsAffected
			return res.Error
		})
		if err != nil {
			return total, err
		}
		total += affected
		if len(ids) < deleteBatchSize {
			return total, nil
		}
	}
}

func archiveNeverAliveNodes(ctx context.Context, db *gorm.DB, cutoff time.Time) (int64, error) {
	// Silence is not evidence: a node can only be retired on checks actually
	// made about it. Without this, an account whose quota is spent stops being
	// probed, its nodes then look like they have "never succeeded recently",
	// and retirement would turn a temporary account outage into permanent loss.
	// State and evidence predicates both live in the UPDATE's outer WHERE
	// so EPQ can recheck them after a lock wait (B10#2, C-M1).
	// Keep aggregates set-based; the correlated EXISTS probes use
	// idx_nic_node_time rather than a per-node aggregate. Cross-table reads
	// still use the statement snapshot; alive votes close the remaining
	// persist/archive race by reviving the in-flight success (C-M1).
	// ever_succeeded is the non-prunable guard (R11 B-2): the row-based
	// NOT EXISTS alone mis-archives a node whose success rows aged out
	// of retention. Both stay — the marker covers pruned history, the
	// NOT EXISTS covers a success that landed after this pass stamped.
	query := "UPDATE nodes SET archived_at = ? WHERE alive = false AND archived_at IS NULL" +
		" AND ever_succeeded = false" +
		" AND NOT EXISTS (SELECT 1 FROM node_initial_checks c" +
		" WHERE c.node_id = nodes.id AND c.latency_ms <> -1)" +
		" AND EXISTS (SELECT 1 FROM node_initial_checks c" +
		" WHERE c.node_id = nodes.id AND " + dbtime.Column(db, "c.checked_at") + " > ?)" +
		" AND id IN (" +
		"SELECT n.id FROM nodes n JOIN (" +
		"SELECT node_id, MAX(CASE WHEN latency_ms <> -1 THEN 1 ELSE 0 END) AS has_success," +
		" MAX(" + dbtime.Column(db, "checked_at") + ") AS last_probe FROM node_initial_checks WHERE node_id IN ? GROUP BY node_id" +
		") c ON c.node_id = n.id" +
		" WHERE n.id IN ? AND n.alive = false AND n.archived_at IS NULL AND n.ever_succeeded = false" +
		" AND " + dbtime.Column(db, "n.created_at") + " < ? AND c.has_success = 0" +
		" AND c.last_probe > ?)"
	return archiveCandidatePages(ctx, db, query, func(now, freshCutoff time.Time, ids []string) []any {
		fresh := dbtime.Value(db, freshCutoff)
		return []any{now, fresh, ids, ids, dbtime.Value(db, cutoff), fresh}
	})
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
	// C-M1: expose success and probe evidence to outer predicate rechecks.
	// The count only grows while checker writes; history retention runs in
	// this cleanup goroutine before archiving, so a correlated COUNT would
	// add hot-table work without covering another dangerous direction.
	// ever_succeeded is the non-prunable guard (R11 B-2): the row-based
	// NOT EXISTS alone mis-archives a node whose success rows aged out
	// of retention. Both stay — the marker covers pruned history, the
	// NOT EXISTS covers a success that landed after this pass stamped.
	query := "UPDATE nodes SET archived_at = ? WHERE alive = false AND archived_at IS NULL" +
		" AND ever_succeeded = false" +
		" AND NOT EXISTS (SELECT 1 FROM node_initial_checks c" +
		" WHERE c.node_id = nodes.id AND c.latency_ms <> -1)" +
		" AND EXISTS (SELECT 1 FROM node_initial_checks c" +
		" WHERE c.node_id = nodes.id AND " + dbtime.Column(db, "c.checked_at") + " > ?)" +
		" AND id IN (" +
		"SELECT n.id FROM nodes n JOIN (" +
		"SELECT node_id, COUNT(*) AS checks," +
		" MAX(CASE WHEN latency_ms <> -1 THEN 1 ELSE 0 END) AS has_success," +
		" MAX(" + dbtime.Column(db, "checked_at") + ") AS last_probe FROM node_initial_checks WHERE node_id IN ? GROUP BY node_id" +
		") c ON c.node_id = n.id" +
		" WHERE n.id IN ? AND n.alive = false AND n.archived_at IS NULL AND n.ever_succeeded = false" +
		" AND c.has_success = 0 AND c.checks >= ?" +
		" AND c.last_probe > ?)"
	return archiveCandidatePages(ctx, db, query, func(now, freshCutoff time.Time, ids []string) []any {
		fresh := dbtime.Value(db, freshCutoff)
		return []any{now, fresh, ids, ids, minChecks, fresh}
	})
}

// archiveExhaustedNodes retires dead nodes that have been probed enough times
// to be judged and still have not succeeded within the cutoff. Unlike
// archiveStaleDeadNodes it demands a minimum number of checks, so a node added
// moments ago cannot be retired before it was ever given a fair chance, and the
// success-exists guard keeps it disjoint from archiveNeverAliveNodes.
func archiveExhaustedNodes(ctx context.Context, db *gorm.DB, cutoff time.Time, minChecks int) (int64, error) {
	// The check floor counts failures AFTER the last success, not lifetime
	// checks: a lifetime count is permanently true for old nodes and let
	// this pass retire them inside the stale-dead retention window
	// (B10#5). Same probe-evidence rule as the never-alive pass: an
	// account out of quota is not probed, so its nodes carry no fresh
	// evidence and must not be retired on the absence of it.
	// R14 D-01: effective last_success is the later of the surviving-row
	// aggregate and the persisted nodes.last_success_at — after a long
	// unprobed stretch the success row is pruned, the aggregate goes
	// NULL, and both the cutoff comparison and the failures lower bound
	// would silently never fire.
	// C-M1: the outer success guard covers a concurrent success moving
	// last_success forward and resetting the failure count. Other concurrent
	// checks only add failures; retention is serialized in this goroutine,
	// so no correlated failure aggregate is needed.
	checked := dbtime.Column(db, "checked_at")
	probe := dbtime.Column(db, "c.checked_at")
	success := archiveLastSuccess(db, "e.last_success")
	query := "WITH evidence AS (" +
		"SELECT node_id, MAX(CASE WHEN latency_ms >= 0 THEN " + checked + " END) AS last_success," +
		" MAX(" + checked + ") AS last_probe FROM node_initial_checks WHERE node_id IN ? GROUP BY node_id" +
		"), failures AS (" +
		"SELECT c.node_id, COUNT(*) AS checks FROM node_initial_checks c" +
		" JOIN evidence e ON e.node_id = c.node_id" +
		" JOIN nodes n ON n.id = c.node_id" +
		" WHERE c.latency_ms < 0 AND " + probe + " > (" + success + ") GROUP BY c.node_id" +
		") UPDATE nodes SET archived_at = ? WHERE alive = false AND archived_at IS NULL" +
		" AND NOT EXISTS (SELECT 1 FROM node_initial_checks c" +
		" WHERE c.node_id = nodes.id AND c.latency_ms >= 0 AND " + probe + " > ?)" +
		" AND EXISTS (SELECT 1 FROM node_initial_checks c" +
		" WHERE c.node_id = nodes.id AND " + probe + " > ?)" +
		" AND id IN (" +
		"SELECT n.id FROM nodes n JOIN evidence e ON e.node_id = n.id" +
		" JOIN failures f ON f.node_id = n.id" +
		" WHERE n.id IN ? AND n.alive = false AND n.archived_at IS NULL" +
		" AND f.checks >= ? AND (" + success + ") <= ?" +
		" AND e.last_probe > ?)"
	return archiveCandidatePages(ctx, db, query, func(now, freshCutoff time.Time, ids []string) []any {
		expired, fresh := dbtime.Value(db, cutoff), dbtime.Value(db, freshCutoff)
		return []any{ids, now, expired, fresh, ids, minChecks, expired, fresh}
	})
}

// The history aggregate already contains normalized instants. Compare it
// with the persisted success even if its original check has been pruned.
func archiveLastSuccess(db *gorm.DB, history string) string {
	last := dbtime.Column(db, "n.last_success_at")
	return "CASE WHEN " + history + " IS NULL OR " + last + " > " + history +
		" THEN " + last + " ELSE " + history + " END"
}

// archiveStaleDeadNodes retires currently-dead nodes whose most recent
// successful check is older than the cutoff. Rows are kept (not deleted) so
// the unique hash index keeps blocking re-ingestion of the same dead
// endpoint by free sources, same contract as archiveNeverAliveNodes.
func archiveStaleDeadNodes(ctx context.Context, db *gorm.DB, cutoff time.Time) (int64, error) {
	// Recent-probe evidence is required here too (audit 10-3): without
	// it, a node whose probing stopped (quota, paused scheduler) was
	// retired on an old alive=false alone, bypassing the protection the
	// other passes apply.
	// R14 D-01: same persisted last_success_at fallback as
	// archiveExhaustedNodes — a pruned success row must not make the
	// aggregate NULL and disable this rule for the node forever.
	// C-M1: success and probe evidence must also be outer predicates;
	// the candidate aggregate alone cannot provide EPQ predicate rechecks.
	checked := dbtime.Column(db, "checked_at")
	probe := dbtime.Column(db, "c.checked_at")
	query := "UPDATE nodes SET archived_at = ? WHERE alive = false AND archived_at IS NULL" +
		" AND NOT EXISTS (SELECT 1 FROM node_initial_checks c" +
		" WHERE c.node_id = nodes.id AND c.latency_ms <> -1 AND " + probe + " > ?)" +
		" AND EXISTS (SELECT 1 FROM node_initial_checks c" +
		" WHERE c.node_id = nodes.id AND " + probe + " > ?)" +
		" AND id IN (" +
		"SELECT n.id FROM nodes n JOIN (" +
		"SELECT node_id, MAX(CASE WHEN latency_ms <> -1 THEN " + checked + " END) AS last_success," +
		" MAX(" + checked + ") AS last_probe FROM node_initial_checks WHERE node_id IN ? GROUP BY node_id" +
		") c ON c.node_id = n.id" +
		" WHERE n.id IN ? AND n.alive = false AND n.archived_at IS NULL" +
		" AND (" + archiveLastSuccess(db, "c.last_success") + ") <= ?" +
		" AND c.last_probe > ?)"
	return archiveCandidatePages(ctx, db, query, func(now, freshCutoff time.Time, ids []string) []any {
		expired, fresh := dbtime.Value(db, cutoff), dbtime.Value(db, freshCutoff)
		return []any{now, expired, fresh, ids, ids, expired, fresh}
	})
}
