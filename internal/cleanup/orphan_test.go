package cleanup

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/scoring"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const orphanDeepColumns = "id node_id checker_tag avg_latency_ms jitter_ms speed_kbps streaming_result metadata source checked_at"

func checkOrphanAntiJoin(t *testing.T) func(string) {
	return func(query string) {
		for _, want := range []string{
			"LEFT JOIN node_deep_checks",
			"d.source = 'direct'",
			"d.node_id IS NULL",
		} {
			if !strings.Contains(query, want) {
				t.Errorf("prune query missing %q: %.200s", want, query)
			}
		}
	}
}

// captureNodeAggregate records the nodes UPDATE payload: GORM appends an
// auto updated_at bind value, so dbtest Args cannot pin the aggregate values.
func captureNodeAggregate(t *testing.T, db *gorm.DB) *map[string]any {
	t.Helper()
	got := map[string]any{}
	if err := db.Callback().Update().Before("gorm:update").Register("test:c_l14_aggregate", func(tx *gorm.DB) {
		if values, ok := tx.Statement.Dest.(map[string]any); ok {
			for k, v := range values {
				got[k] = v
			}
		}
	}); err != nil {
		t.Fatalf("register update capture: %v", err)
	}
	return &got
}

func assertNodeAggregate(t *testing.T, got map[string]any, eff int, grade string, score float64) {
	t.Helper()
	if got["eff_latency_ms"] != eff || got["grade"] != grade || got["score"] != score {
		t.Fatalf("node aggregate = eff %v grade %v score %v, want %d %q %v",
			got["eff_latency_ms"], got["grade"], got["score"], eff, grade, score)
	}
}

// C-L14: deleting one orphan tag score must immediately recompute the node
// aggregate from the remaining evidence-bearing tag rows.
func TestPruneOrphanTagScoresRecomputesRemainingTag(t *testing.T) {
	nodeID := uuid.New()
	now := time.Now()
	deepRow := dbtest.Row{1, nodeID.String(), "a", 40, 1, 200, "{}", "{}", "direct", now}
	db := dbtest.Open(t, dbtest.Step{
		SQL:     "LEFT JOIN node_deep_checks",
		Columns: "node_id",
		Rows:    []dbtest.Row{{nodeID.String()}},
		Check:   checkOrphanAntiJoin(t),
	}, dbtest.Step{
		SQL: "BEGIN", Write: true,
	}, dbtest.Step{
		SQL:     "FOR UPDATE",
		Columns: "id",
		Rows:    []dbtest.Row{{nodeID.String()}},
	}, dbtest.Step{
		SQL:     "LEFT JOIN node_deep_checks",
		Columns: "node_id checker_tag",
		Rows:    []dbtest.Row{{nodeID.String(), "b"}},
		Check:   checkOrphanAntiJoin(t),
	}, dbtest.Step{
		SQL:   "DELETE FROM node_tag_scores",
		Write: true,
		Check: checkOrphanAntiJoin(t),
	}, dbtest.Step{
		SQL: "configs", Columns: "key value",
	}, dbtest.Step{
		SQL: "FROM \"node_tag_scores\"", Columns: "coalesce",
		Rows: []dbtest.Row{{0.9}},
	}, dbtest.Step{
		SQL: `FROM "node_deep_checks"`, Columns: orphanDeepColumns,
		Rows: []dbtest.Row{deepRow},
	}, dbtest.Step{
		SQL:   "UPDATE \"nodes\"",
		Write: true,
	}, dbtest.Step{
		SQL: "COMMIT", Write: true,
	})
	got := captureNodeAggregate(t, db)
	rows, err := pruneOrphanTagScores(context.Background(), db, scoring.NewService(db))
	if err != nil {
		t.Fatalf("pruneOrphanTagScores() error = %v", err)
	}
	if rows != 1 {
		t.Fatalf("pruneOrphanTagScores() rows = %d, want 1", rows)
	}
	assertNodeAggregate(t, *got, 42, "S", 0.9)
}

// C-L14: removing the last tag score must clear score, grade, and effective
// latency when no direct observation remains.
func TestPruneOrphanTagScoresRecomputesEmptyAggregate(t *testing.T) {
	nodeID := uuid.New()
	db := dbtest.Open(t, dbtest.Step{
		SQL:     "LEFT JOIN node_deep_checks",
		Columns: "node_id",
		Rows:    []dbtest.Row{{nodeID.String()}},
		Check:   checkOrphanAntiJoin(t),
	}, dbtest.Step{
		SQL: "BEGIN", Write: true,
	}, dbtest.Step{
		SQL:     "FOR UPDATE",
		Columns: "id",
		Rows:    []dbtest.Row{{nodeID.String()}},
	}, dbtest.Step{
		SQL:     "LEFT JOIN node_deep_checks",
		Columns: "node_id checker_tag",
		Rows:    []dbtest.Row{{nodeID.String(), "default"}},
		Check:   checkOrphanAntiJoin(t),
	}, dbtest.Step{
		SQL:   "DELETE FROM node_tag_scores",
		Write: true,
		Check: checkOrphanAntiJoin(t),
	}, dbtest.Step{
		SQL: "configs", Columns: "key value",
	}, dbtest.Step{
		SQL: "FROM \"node_tag_scores\"", Columns: "coalesce",
		Rows: []dbtest.Row{{0.0}},
	}, dbtest.Step{
		SQL: `FROM "node_deep_checks"`, Columns: orphanDeepColumns,
	}, dbtest.Step{
		SQL:   "UPDATE \"nodes\"",
		Write: true,
	}, dbtest.Step{
		SQL: "COMMIT", Write: true,
	})
	got := captureNodeAggregate(t, db)
	rows, err := pruneOrphanTagScores(context.Background(), db, scoring.NewService(db))
	if err != nil {
		t.Fatalf("pruneOrphanTagScores() error = %v", err)
	}
	if rows != 1 {
		t.Fatalf("pruneOrphanTagScores() rows = %d, want 1", rows)
	}
	assertNodeAggregate(t, *got, 0, "", 0.0)
}

func TestPruneOrphanTagScoresChunksNodeIDs(t *testing.T) {
	nodeIDs := make([]uuid.UUID, deleteBatchSize+1)
	initialRows := make([]dbtest.Row, 0, len(nodeIDs))
	for i := range nodeIDs {
		nodeIDs[i] = uuid.New()
		initialRows = append(initialRows, dbtest.Row{nodeIDs[i].String()})
	}

	deleteCount := 0
	steps := []dbtest.Step{
		{
			SQL:     "LEFT JOIN node_deep_checks",
			Columns: "node_id",
			Rows:    initialRows,
			Check:   checkOrphanAntiJoin(t),
		},
	}
	// Each batch is its own transaction now (reaudit5 L5), so BEGIN/COMMIT
	// bracket every batch and locks release between them.
	batches := chunkUUIDs(nodeIDs, orphanPruneBatchSize)
	for batchIdx, nodeIDBatch := range batches {
		lockedRows := make([]dbtest.Row, 0, len(nodeIDBatch))
		for _, nodeID := range nodeIDBatch {
			lockedRows = append(lockedRows, dbtest.Row{nodeID.String()})
		}
		steps = append(steps,
			dbtest.Step{SQL: "BEGIN", Write: true},
			dbtest.Step{
				SQL:     "FOR UPDATE",
				Columns: "id",
				Rows:    lockedRows,
			},
			dbtest.Step{
				SQL:     "LEFT JOIN node_deep_checks",
				Columns: "node_id checker_tag",
				Rows:    []dbtest.Row{{nodeIDBatch[0].String(), "tag"}},
			},
			dbtest.Step{
				SQL:   "DELETE FROM node_tag_scores",
				Write: true,
				Check: func(sql string) {
					deleteCount++
				},
			},
		)
		if batchIdx == 0 {
			// F1-12: aggregate params are cached after the first batch;
			// only the cold load reads configs.
			steps = append(steps, dbtest.Step{SQL: "configs", Columns: "key value"})
		}
		steps = append(steps,
			dbtest.Step{SQL: `FROM "node_tag_scores"`, Columns: "coalesce", Rows: []dbtest.Row{{0.9}}},
			dbtest.Step{SQL: "node_deep_checks", Columns: orphanDeepColumns},
			dbtest.Step{SQL: `UPDATE "nodes"`, Write: true},
			dbtest.Step{SQL: "COMMIT", Write: true},
		)
	}

	db := dbtest.Open(t, steps...)
	pruned, err := pruneOrphanTagScores(context.Background(), db, scoring.NewService(db))
	if err != nil {
		t.Fatalf("pruneOrphanTagScores returned an error: %v", err)
	}
	if deleteCount != len(batches) {
		t.Fatalf("expected %d batch deletes, got %d", len(batches), deleteCount)
	}
	if pruned != int64(len(batches)) {
		t.Fatalf("expected pruned=%d (one row per batch), got %d", len(batches), pruned)
	}
}
