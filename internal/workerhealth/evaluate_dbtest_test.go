package workerhealth

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// The aggregates are computed in Go from detail rows (R3-01): 30 checked
// nodes with no successful probe for the Worker, 10 airport nodes at
// 100ms effective latency.
func cfDetailRows() []dbtest.Row {
	rows := make([]dbtest.Row, 30)
	for i := range rows {
		rows[i] = dbtest.Row{"w.test", "192.0.2.1", nil}
	}
	return rows
}

func airDetailRows() []dbtest.Row {
	rows := make([]dbtest.Row, 10)
	for i := range rows {
		rows[i] = dbtest.Row{100.0}
	}
	return rows
}

// Round 4 4-10: the state row and its history are one decision — a failed
// history insert must roll the state change back instead of leaving a state
// change with no audit trail (and vice versa). The read-decide-write now runs
// under the row lock in one transaction (reaudit RA-18): ensure-row insert,
// FOR UPDATE read, state update, history insert.
func TestEvaluateRunHistoryFailureRollsBackState(t *testing.T) {
	now := time.Now()
	since := now.Add(-13 * time.Hour)
	steps := []dbtest.Step{
		{SQL: "WITH dc AS", Columns: "sni server val", Rows: cfDetailRows()},
		{SQL: "WITH dc AS", Columns: "val", Rows: airDetailRows()},
		{SQL: "SELECT worker_id FROM worker_health", Columns: "worker_id"},
		{SQL: "BEGIN", Write: true},
		{SQL: `INSERT INTO "worker_health"`, Write: true},
		{SQL: `FROM "worker_health"`, Columns: "worker_id state cons_bad cons_good inconclusive_streak state_since baseline_eff opened_at last_evaluated_run_id updated_at",
			Rows: []dbtest.Row{{"w.test", "open", 0, 0, 0, since, 0, nil, "", now}}},
		{SQL: `UPDATE "worker_health"`, Write: true},
		{SQL: `INSERT INTO "worker_health_history"`, Err: dbtest.ErrRead},
		{SQL: "ROLLBACK", Write: true},
	}
	db := dbtest.Open(t, steps...)
	if err := EvaluateRun(context.Background(), db, "run-1"); err == nil {
		t.Fatal("history write failure must surface as an error")
	}
}

// The symmetric case: a failed state save rolls back before any history is
// written, so the audit trail cannot record a transition that never landed.
func TestEvaluateRunStateFailureRollsBack(t *testing.T) {
	now := time.Now()
	since := now.Add(-13 * time.Hour)
	steps := []dbtest.Step{
		{SQL: "WITH dc AS", Columns: "sni server val", Rows: cfDetailRows()},
		{SQL: "WITH dc AS", Columns: "val", Rows: airDetailRows()},
		{SQL: "SELECT worker_id FROM worker_health", Columns: "worker_id"},
		{SQL: "BEGIN", Write: true},
		{SQL: `INSERT INTO "worker_health"`, Write: true},
		{SQL: `FROM "worker_health"`, Columns: "worker_id state cons_bad cons_good inconclusive_streak state_since baseline_eff opened_at last_evaluated_run_id updated_at",
			Rows: []dbtest.Row{{"w.test", "open", 0, 0, 0, since, 0, nil, "", now}}},
		{SQL: `UPDATE "worker_health"`, Write: true, Err: dbtest.ErrRead},
		{SQL: "ROLLBACK", Write: true},
	}
	db := dbtest.Open(t, steps...)
	if err := EvaluateRun(context.Background(), db, "run-1"); err == nil {
		t.Fatal("state write failure must surface as an error")
	}
}

// Reaudit V-WH: a run whose verdict already landed on the row must not
// advance the breaker a second time when replayed.
func TestEvaluateRunReplayIsNoOp(t *testing.T) {
	now := time.Now()
	since := now.Add(-13 * time.Hour)
	steps := []dbtest.Step{
		{SQL: "WITH dc AS", Columns: "sni server val", Rows: cfDetailRows()},
		{SQL: "WITH dc AS", Columns: "val", Rows: airDetailRows()},
		{SQL: "SELECT worker_id FROM worker_health", Columns: "worker_id"},
		{SQL: "BEGIN", Write: true},
		{SQL: `INSERT INTO "worker_health"`, Write: true},
		{SQL: `FROM "worker_health"`, Columns: "worker_id state cons_bad cons_good inconclusive_streak state_since baseline_eff opened_at last_evaluated_run_id updated_at",
			Rows: []dbtest.Row{{"w.test", "open", 0, 0, 0, since, 0, nil, "run-1", now}}},
		{SQL: "COMMIT", Write: true},
	}
	db := dbtest.Open(t, steps...)
	if err := EvaluateRun(context.Background(), db, "run-1"); err != nil {
		t.Fatalf("replayed run must be a clean no-op, got %v", err)
	}
}
