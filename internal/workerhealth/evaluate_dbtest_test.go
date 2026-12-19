package workerhealth

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// Round 4 4-10: the state row and its history are one decision — a failed
// history insert must roll the state change back instead of leaving a state
// change with no audit trail (and vice versa).
func TestEvaluateRunHistoryFailureRollsBackState(t *testing.T) {
	now := time.Now()
	since := now.Add(-13 * time.Hour)
	steps := []dbtest.Step{
		{SQL: "WITH dc AS", Columns: "sni n valid ents med", Rows: []dbtest.Row{{"w.test", 30, 0, 1, nil}}},
		{SQL: "WITH dc AS", Columns: "n valid med", Rows: []dbtest.Row{{10, 10, 100.0}}},
		{SQL: `FROM "worker_health"`, Columns: "worker_id state cons_bad cons_good inconclusive_streak state_since baseline_eff opened_at updated_at",
			Rows: []dbtest.Row{{"w.test", "open", 0, 0, 0, since, 0, nil, now}}},
		{SQL: "BEGIN", Write: true},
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
		{SQL: "WITH dc AS", Columns: "sni n valid ents med", Rows: []dbtest.Row{{"w.test", 30, 0, 1, nil}}},
		{SQL: "WITH dc AS", Columns: "n valid med", Rows: []dbtest.Row{{10, 10, 100.0}}},
		{SQL: `FROM "worker_health"`, Columns: "worker_id state cons_bad cons_good inconclusive_streak state_since baseline_eff opened_at updated_at",
			Rows: []dbtest.Row{{"w.test", "open", 0, 0, 0, since, 0, nil, now}}},
		{SQL: "BEGIN", Write: true},
		{SQL: `UPDATE "worker_health"`, Write: true, Err: dbtest.ErrRead},
		{SQL: "ROLLBACK", Write: true},
	}
	db := dbtest.Open(t, steps...)
	if err := EvaluateRun(context.Background(), db, "run-1"); err == nil {
		t.Fatal("state write failure must surface as an error")
	}
}
