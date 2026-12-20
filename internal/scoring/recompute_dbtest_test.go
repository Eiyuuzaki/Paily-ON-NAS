package scoring

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// C-L14: the cleanup entry point uses the same aggregate query and materialized
// node update as normal scoring.
func TestRecomputeNodeAggregatesUpdatesNode(t *testing.T) {
	nodeID := uuid.New()
	now := time.Now()
	deepColumns := "id node_id checker_tag avg_latency_ms jitter_ms speed_kbps streaming_result metadata source checked_at"
	deepRow := dbtest.Row{1, nodeID.String(), "test", 40, 1, 200, "{}", "{}", "direct", now}

	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "configs", Columns: "key value"},
		dbtest.Step{
			SQL:     `FROM "node_tag_scores"`,
			Columns: "coalesce",
			Rows:    []dbtest.Row{{0.9}},
		},
		dbtest.Step{
			SQL:     `FROM "node_deep_checks"`,
			Columns: deepColumns,
			Rows:    []dbtest.Row{deepRow},
		},
		dbtest.Step{
			SQL:   `UPDATE "nodes"`,
			Write: true,
		},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	// GORM appends an auto updated_at bind value, so capture the update
	// payload instead of pinning dbtest Args.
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
	if err := db.Transaction(func(tx *gorm.DB) error {
		return NewService(db).RecomputeNodeAggregates(context.Background(), tx, []uuid.UUID{nodeID})
	}); err != nil {
		t.Fatalf("RecomputeNodeAggregates() error = %v", err)
	}
	if got["eff_latency_ms"] != 42 || got["grade"] != "S" || got["score"] != 0.9 {
		t.Fatalf("node aggregate = eff %v grade %v score %v, want 42 \"S\" 0.9",
			got["eff_latency_ms"], got["grade"], got["score"])
	}
}

// F1-12: the second recompute inside the TTL window must not re-read
// configs; dbtest fails on any unexpected statement, so the missing
// configs step in round two is the assertion.
func TestRecomputeNodeAggregatesCachesAggregateParams(t *testing.T) {
	nodeID := uuid.New()
	now := time.Now()
	deepColumns := "id node_id checker_tag avg_latency_ms jitter_ms speed_kbps streaming_result metadata source checked_at"
	deepRow := dbtest.Row{1, nodeID.String(), "test", 40, 1, 200, "{}", "{}", "direct", now}
	round := func(withConfigs bool) []dbtest.Step {
		steps := []dbtest.Step{{SQL: "BEGIN", Write: true}}
		if withConfigs {
			steps = append(steps, dbtest.Step{SQL: "configs", Columns: "key value"})
		}
		return append(steps,
			dbtest.Step{SQL: `FROM "node_tag_scores"`, Columns: "coalesce", Rows: []dbtest.Row{{0.9}}},
			dbtest.Step{SQL: `FROM "node_deep_checks"`, Columns: deepColumns, Rows: []dbtest.Row{deepRow}},
			dbtest.Step{SQL: `UPDATE "nodes"`, Write: true},
			dbtest.Step{SQL: "COMMIT", Write: true})
	}
	db := dbtest.Open(t, append(round(true), round(false)...)...)
	scorer := NewService(db)
	for i := 0; i < 2; i++ {
		if err := db.Transaction(func(tx *gorm.DB) error {
			return scorer.RecomputeNodeAggregates(context.Background(), tx, []uuid.UUID{nodeID})
		}); err != nil {
			t.Fatalf("recompute round %d: %v", i+1, err)
		}
	}
}
