package checker

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"gorm.io/gorm/clause"
)

// Anchor the vote at the node's latest measurement, not delivery time. Limit
// each node to three recent votes. If the primary window has only one vote,
// allow the immediate predecessor within a bounded horizon (e.g. a 6h cron
// and a 4h primary window). A missing observation is never a negative vote.
func recentVotesQuery(dialect string) string {
	if dialect == "sqlite" {
		return `WITH ranked AS (
    SELECT node_id, latency_ms, checked_at,
           row_number() OVER w AS pos, first_value(checked_at) OVER w AS newest
    FROM node_initial_checks WHERE node_id IN ?
    WINDOW w AS (PARTITION BY node_id ORDER BY checked_at DESC, id DESC)
)
SELECT node_id, count(*) FILTER (WHERE latency_ms >= 0) AS ok_count,
       count(*) FILTER (WHERE latency_ms < 0) AS bad_count
FROM ranked WHERE pos <= 3 AND (
    julianday(checked_at) >= julianday(newest) - ? / 1440.0
    OR (pos = 2 AND julianday(checked_at) >= julianday(newest) - ? / 24.0))
GROUP BY node_id`
	}
	return `WITH ranked AS (
    SELECT node_id, latency_ms, checked_at,
           row_number() OVER w AS pos, first_value(checked_at) OVER w AS newest
    FROM node_initial_checks WHERE node_id IN ?
    WINDOW w AS (PARTITION BY node_id ORDER BY checked_at DESC, id DESC)
)
SELECT node_id, count(*) FILTER (WHERE latency_ms >= 0) AS ok_count,
       count(*) FILTER (WHERE latency_ms < 0) AS bad_count
FROM ranked WHERE pos <= 3 AND (
    checked_at >= newest - ? * interval '1 minute'
    OR (pos = 2 AND checked_at >= newest - ? * interval '1 hour'))
GROUP BY node_id`
}

const roundVotes = `SELECT node_id, count(*) FILTER (WHERE latency_ms >= 0) AS ok_count,
       count(*) FILTER (WHERE latency_ms < 0) AS bad_count
FROM node_initial_checks WHERE node_id IN ? AND check_run_id = ? GROUP BY node_id`

// The caller supplies a transaction so partial verdicts never reach cleanup.
func (h *Handler) batchAliveDecision(ctx context.Context, nodeIDs []uuid.UUID, runID uuid.UUID, minutes, sparseHours int) ([]uuid.UUID, error) {
	type vote struct {
		NodeID            uuid.UUID
		OkCount, BadCount int
	}
	db := h.db.WithContext(ctx)
	// Global ID order before chunking: every batch locks rows in the same
	// ascending sequence cleanup uses, so concurrent rounds cannot deadlock
	// on opposite lock orders (B05-06).
	nodeIDs = append([]uuid.UUID(nil), nodeIDs...)
	slices.SortFunc(nodeIDs, func(a, b uuid.UUID) int {
		return strings.Compare(a.String(), b.String())
	})
	var dead []uuid.UUID
	for _, batch := range chunkUUIDs(nodeIDs, 10000) {
		var rows []vote
		query, args := recentVotesQuery(db.Dialector.Name()), []any{batch, minutes, sparseHours}
		if minutes == 0 {
			query, args = roundVotes, []any{batch, runID}
		}
		if err := db.Raw(query, args...).Scan(&rows).Error; err != nil {
			return nil, fmt.Errorf("alive votes: %w", err)
		}
		var alive []uuid.UUID
		start := len(dead)
		for _, row := range rows {
			if row.OkCount > 0 && row.OkCount >= row.BadCount {
				alive = append(alive, row.NodeID)
			} else if row.BadCount > 0 {
				dead = append(dead, row.NodeID)
			}
		}

		if db.Dialector.Name() == "postgres" {
			ids := make([]uuid.UUID, 0, len(alive)+len(dead)-start)
			ids = append(ids, alive...)
			ids = append(ids, dead[start:]...)
			if len(ids) > 0 {
				// C-M1 (defect A): Match cleanup prune's id ASC lock order
				// across both updates, since UPDATE scan order is not
				// guaranteed and could otherwise create a lock cycle.
				var lockedIDs []uuid.UUID
				if err := db.Model(&model.Node{}).
					Where("id IN ?", ids).
					Order("id").
					Clauses(clause.Locking{Strength: "UPDATE"}).
					Pluck("id", &lockedIDs).Error; err != nil {
					return nil, fmt.Errorf("lock alive votes: %w", err)
				}
			}
		}

		for i, ids := range [][]uuid.UUID{alive, dead[start:]} {
			if len(ids) == 0 {
				continue
			}
			result := db.Model(&model.Node{})
			if i == 0 {
				// C-M1: alive needs ok > 0 && ok >= bad in the recent
				// vote window, so an in-flight new success contradicts the
				// archive evidence. Archived nodes are excluded from probes;
				// their alive votes are from rounds already in flight when
				// cleanup archived them. Only revive mapped archived nodes:
				// pruneMappings would immediately reclaim an unmapped node
				// and release its hash, causing node and hash churn.
				// processRound is retried until check_works.finished_at is set,
				// including a crash after persistRound but before this update;
				// no extra revival scan is needed.
				result = result.Where(
					"id IN ? AND hash NOT LIKE '%#m%' AND (archived_at IS NULL OR EXISTS (SELECT 1 FROM node_sources WHERE node_id = nodes.id))",
					ids,
				).Updates(map[string]any{"alive": true, "archived_at": nil})
			} else {
				result = result.Where("archived_at IS NULL AND id IN ?", ids).Update("alive", i == 0)
			}
			if err := result.Error; err != nil {
				return nil, fmt.Errorf("persist alive votes: %w", err)
			}
		}
	}
	return dead, nil
}
