package cleanup

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/scoring"
)

func TestDisabledPruningStillRefreshesTimeHealth(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{
		{"fetch_history_window_days", "0"}, {"fetch_dead_window_days", "0"}, {"check_run_history_days", "0"}, {"node_never_alive_retention_days", "0"}, {"node_dead_retention_days", "0"}, {"node_never_alive_min_checks", "0"}, {"node_exhausted_min_checks", "0"}, {"cleanup_interval_minutes", "17"}}},
		// R11 B-2: ever-succeeded stamping runs before pruning even
		// when every pruning/archive window is disabled.
		// Stamp pages over nodes with id-ordered pre-locking (L4/L5).
		dbtest.Step{SQL: "SELECT id FROM nodes", Columns: "id", Rows: []dbtest.Row{{"00000000-0000-0000-0000-000000000001"}}},
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "ORDER BY id FOR NO KEY UPDATE", Columns: "id"},
		dbtest.Step{SQL: "UPDATE nodes SET ever_succeeded = true", Write: true},
		dbtest.Step{SQL: "UPDATE nodes SET last_success_at", Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
		// Orphan scan outside a transaction; no affected rows, no batch.
		dbtest.Step{SQL: "LEFT JOIN node_deep_checks", Columns: "node_id", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: "latency_ms >= 0", Columns: "node_id hour alive_count total_count"}, dbtest.Step{SQL: "BEGIN", Write: true}, dbtest.Step{SQL: "DELETE FROM node_time_health", Write: true}, dbtest.Step{SQL: "COMMIT", Write: true})
	if interval, err := doCleanup(context.Background(), db, nil, scoring.NewService(db)); err != nil || interval != 17*time.Minute {
		t.Fatalf("interval: %v err=%v", interval, err)
	}
}
