package checker

import (
	"context"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestZeroWindowCountsThisRoundOnly(t *testing.T) {
	id, run := uuid.New(), uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "FOR UPDATE",
			Columns: "id",
			Rows:    []dbtest.Row{{id.String()}},
		},
		dbtest.Step{
			SQL:     "check_run_id =",
			Args:    dbtest.Row{id.String(), run.String()},
			Columns: "node_id ok_count bad_count",
			Rows:    []dbtest.Row{{id.String(), int64(0), int64(1)}},
		},
		dbtest.Step{SQL: "UPDATE", Write: true},
	)
	h := &Handler{db: db}
	if got, err := h.batchAliveDecision(context.Background(), []uuid.UUID{id}, run, 0, 24); err != nil || len(got) != 1 || got[0] != id {
		t.Fatalf("this round's failed sample was lost: %v", got)
	}
}

func TestVoteTieSurvivesAndSilenceIsNotFailure(t *testing.T) {
	id, silent := uuid.New(), uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "FOR UPDATE",
			Columns: "id",
			Rows:    []dbtest.Row{{id.String()}},
		},
		dbtest.Step{
			SQL:     "FROM node_initial_checks",
			Columns: "node_id ok_count bad_count",
			Rows:    []dbtest.Row{{id.String(), int64(1), int64(1)}},
		},
		dbtest.Step{
			SQL:   "UPDATE",
			Write: true,
			Check: func(q string) {
				parts := strings.SplitN(q, " WHERE ", 2)
				if !strings.Contains(parts[0], `"archived_at"`) {
					t.Fatal("alive vote did not clear archived_at")
				}
				if len(parts) != 2 || !strings.Contains(parts[1], "EXISTS") || !strings.Contains(parts[1], "node_sources") {
					t.Fatal("alive vote lost the mapping guard for archived nodes")
				}
			},
		},
	)
	dead, err := (&Handler{db: db}).batchAliveDecision(context.Background(), []uuid.UUID{id, silent}, uuid.New(), 240, 24)
	if err != nil || len(dead) != 0 {
		t.Fatalf("unexpected cleanup candidates: %v %v", dead, err)
	}
}

func TestFailedClaimDoesNotDeliverUnownedNodes(t *testing.T) {
	w := serveCheck(t, "/nodes?mode=urgent", "",
		dbtest.Step{SQL: "BEGIN", Write: true}, dbtest.Step{SQL: "pg_advisory_xact_lock", Write: true},
		dbtest.Step{SQL: "urgent_checks", Columns: "node_id"},
		// R11 retry fence: count rows still bearing this run id.
		dbtest.Step{SQL: "urgent_checks", Columns: "count", Rows: []dbtest.Row{{int64(0)}}},
		dbtest.Step{SQL: "checker_runs", Columns: "count", Rows: []dbtest.Row{{int64(0)}}},
		dbtest.Step{SQL: "DELETE", Write: true}, dbtest.Step{SQL: "UPDATE", Write: true},
		dbtest.Step{SQL: "urgent_checks", Columns: "node_id", Rows: []dbtest.Row{{sampleID}}},
		dbtest.Step{SQL: "UPDATE", Write: true, Err: dbtest.ErrRead}, dbtest.Step{SQL: "ROLLBACK", Write: true})
	if w.Code != 500 || strings.Contains(w.Body.String(), sampleID) {
		t.Fatalf("claim failure: %d %s", w.Code, w.Body.String())
	}
}
