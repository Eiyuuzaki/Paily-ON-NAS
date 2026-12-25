package workerhealth

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

func TestEvaluateRunAcceptsWorkerIDLongerThanLegacyColumn(t *testing.T) {
	now := time.Now()
	sni := strings.Repeat("a", 200)
	steps := []dbtest.Step{
		{SQL: "WITH dc AS", Columns: "sni n valid ents med", Rows: []dbtest.Row{{sni, 30, 0, 1, nil}}},
		{SQL: "WITH dc AS", Columns: "n valid med", Rows: []dbtest.Row{{10, 10, 100.0}}},
		{SQL: "SELECT worker_id FROM worker_health", Columns: "worker_id"},
		{SQL: "BEGIN", Write: true},
		{SQL: `INSERT INTO "worker_health"`, Write: true},
		{SQL: `FROM "worker_health"`, Columns: "worker_id state cons_bad cons_good inconclusive_streak state_since baseline_eff opened_at last_evaluated_run_id updated_at",
			Rows: []dbtest.Row{{sni, "open", 0, 0, 0, now, 0, nil, "run-1", now}}},
		{SQL: "COMMIT", Write: true},
	}
	db := dbtest.Open(t, steps...)
	if err := EvaluateRun(context.Background(), db, "run-1"); err != nil {
		t.Fatalf("200-character SNI should be processed: %v", err)
	}
}

func TestEvaluateRunSkipsOverlongWorkerAndProcessesNextWorker(t *testing.T) {
	now := time.Now()
	overlong := strings.Repeat("b", 300)
	steps := []dbtest.Step{
		{SQL: "WITH dc AS", Columns: "sni n valid ents med", Rows: []dbtest.Row{
			{overlong, 30, 0, 1, nil},
			{"w.example", 30, 0, 1, nil},
		}},
		{SQL: "WITH dc AS", Columns: "n valid med", Rows: []dbtest.Row{{10, 10, 100.0}}},
		{SQL: "SELECT worker_id FROM worker_health", Columns: "worker_id"},
		{SQL: "BEGIN", Write: true},
		{SQL: `INSERT INTO "worker_health"`, Write: true},
		{SQL: `FROM "worker_health"`, Columns: "worker_id state cons_bad cons_good inconclusive_streak state_since baseline_eff opened_at last_evaluated_run_id updated_at",
			Rows: []dbtest.Row{{"w.example", "open", 0, 0, 0, now, 0, nil, "run-1", now}}},
		{SQL: "COMMIT", Write: true},
	}
	db := dbtest.Open(t, steps...)
	if err := EvaluateRun(context.Background(), db, "run-1"); err != nil {
		t.Fatalf("overlong worker should be skipped while the normal worker runs: %v", err)
	}
}

func TestEvaluateRunContinuesAfterWorkerTransactionFailure(t *testing.T) {
	now := time.Now()
	steps := []dbtest.Step{
		{SQL: "WITH dc AS", Columns: "sni n valid ents med", Rows: []dbtest.Row{
			{"w.one.example", 30, 0, 1, nil},
			{"w.two.example", 30, 0, 1, nil},
		}},
		{SQL: "WITH dc AS", Columns: "n valid med", Rows: []dbtest.Row{{10, 10, 100.0}}},
		{SQL: "SELECT worker_id FROM worker_health", Columns: "worker_id"},

		{SQL: "BEGIN", Write: true},
		{SQL: `INSERT INTO "worker_health"`, Write: true},
		{SQL: `FROM "worker_health"`, Columns: "worker_id state cons_bad cons_good inconclusive_streak state_since baseline_eff opened_at last_evaluated_run_id updated_at",
			Rows: []dbtest.Row{{"w.one.example", "open", 0, 0, 0, now, 0, nil, "", now}}},
		{SQL: `UPDATE "worker_health"`, Write: true},
		{SQL: `INSERT INTO "worker_health_history"`, Err: dbtest.ErrRead},
		{SQL: "ROLLBACK", Write: true},

		{SQL: "BEGIN", Write: true},
		{SQL: `INSERT INTO "worker_health"`, Write: true},
		{SQL: `FROM "worker_health"`, Columns: "worker_id state cons_bad cons_good inconclusive_streak state_since baseline_eff opened_at last_evaluated_run_id updated_at",
			Rows: []dbtest.Row{{"w.two.example", "open", 0, 0, 0, now, 0, nil, "run-1", now}}},
		{SQL: "COMMIT", Write: true},
	}
	db := dbtest.Open(t, steps...)
	if err := EvaluateRun(context.Background(), db, "run-1"); err == nil {
		t.Fatal("the first worker failure must remain visible")
	}
}
