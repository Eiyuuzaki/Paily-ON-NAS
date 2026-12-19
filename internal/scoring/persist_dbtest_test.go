package scoring

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

// Audit 4-3/4-6: the tag upsert, the node AVG and the node update are one
// transaction, and the AVG counts measured-zero tags (the AVG step returns
// 0.45 for tags 0.9 and 0 — with the old score > 0 filter it read 0.9).
func TestTagScorePersistIsTransactional(t *testing.T) {
	now := time.Now()
	deepCols := "id node_id checker_tag avg_latency_ms jitter_ms speed_kbps streaming_result metadata source checked_at"
	deepRow := dbtest.Row{1, uuid.New().String(), "test", 40, 1, 200, "{}", "{}", "direct", now}
	steps := []dbtest.Step{
		{SQL: `FROM "node_deep_checks"`, Columns: deepCols, Rows: []dbtest.Row{deepRow}},
		{SQL: `FROM "node_deep_checks"`, Columns: deepCols, Rows: []dbtest.Row{deepRow}},
		{SQL: "BEGIN", Write: true},
		// P2-3: the transaction locks the node row before writing.
		{SQL: "FOR UPDATE", Columns: "id", Rows: []dbtest.Row{{uuid.New().String()}}},
		{SQL: `INSERT INTO "node_tag_scores"`, Write: true},
		{SQL: `FROM "node_tag_scores"`, Columns: "coalesce", Rows: []dbtest.Row{{0.45}}},
		// Node-level eff latency reads the newest direct observation (4-3).
		{SQL: `FROM "node_deep_checks"`, Columns: deepCols, Rows: []dbtest.Row{deepRow}},
		{SQL: `UPDATE "nodes"`, Write: true},
		{SQL: "COMMIT", Write: true},
	}
	db := dbtest.Open(t, steps...)
	svc := NewService(db)
	svc.params = scoreParams{alpha: 0.7, wLatency: 0.7, wStability: 0.3, curve: curveExp, latencyAnchorMs: 1500, jitterAnchorMs: 400}
	svc.paramsExpireAt = now.Add(time.Hour)
	if err := svc.ComputeAndUpdateTagScore(context.Background(), uuid.New(), "test"); err != nil {
		t.Fatalf("transactional persist failed: %v", err)
	}
}

// A failed node update rolls the tag upsert back with it.
func TestTagScorePersistRollsBackOnNodeFailure(t *testing.T) {
	now := time.Now()
	deepCols := "id node_id checker_tag avg_latency_ms jitter_ms speed_kbps streaming_result metadata source checked_at"
	deepRow := dbtest.Row{1, uuid.New().String(), "test", 40, 1, 200, "{}", "{}", "direct", now}
	steps := []dbtest.Step{
		{SQL: `FROM "node_deep_checks"`, Columns: deepCols, Rows: []dbtest.Row{deepRow}},
		{SQL: `FROM "node_deep_checks"`, Columns: deepCols, Rows: []dbtest.Row{deepRow}},
		{SQL: "BEGIN", Write: true},
		// P2-3: the transaction locks the node row before writing.
		{SQL: "FOR UPDATE", Columns: "id", Rows: []dbtest.Row{{uuid.New().String()}}},
		{SQL: `INSERT INTO "node_tag_scores"`, Write: true},
		{SQL: `FROM "node_tag_scores"`, Columns: "coalesce", Rows: []dbtest.Row{{0.45}}},
		{SQL: `FROM "node_deep_checks"`, Columns: deepCols, Rows: []dbtest.Row{deepRow}},
		{SQL: `UPDATE "nodes"`, Write: true, Err: dbtest.ErrRead},
		{SQL: "ROLLBACK", Write: true},
	}
	db := dbtest.Open(t, steps...)
	svc := NewService(db)
	svc.params = scoreParams{alpha: 0.7, wLatency: 0.7, wStability: 0.3, curve: curveExp, latencyAnchorMs: 1500, jitterAnchorMs: 400}
	svc.paramsExpireAt = now.Add(time.Hour)
	if err := svc.ComputeAndUpdateTagScore(context.Background(), uuid.New(), "test"); err == nil {
		t.Fatal("node update failure must surface")
	}
}
