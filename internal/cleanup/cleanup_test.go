package cleanup

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

func TestMaxIntAndProbeCutoff(t *testing.T) {
	if got := maxInt(3, 7); got != 7 {
		t.Fatalf("maxInt(3, 7) = %d, want 7", got)
	}
	if got := maxInt(9, 2); got != 9 {
		t.Fatalf("maxInt(9, 2) = %d, want 9", got)
	}
	if got := maxInt(-1, -5); got != -1 {
		t.Fatalf("maxInt(-1, -5) = %d, want -1", got)
	}

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	want := now.Add(-probeEvidenceWindow)
	if got := probeCutoff(now); !got.Equal(want) {
		t.Fatalf("probeCutoff(%v) = %v, want %v", now, got, want)
	}
}

func TestDeleteOldCheckerRunsPreservesDeadLetters(t *testing.T) {
	runID := "run-id"
	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "checker_runs",
			Columns: "id",
			Rows:    []dbtest.Row{{runID}},
			Check: func(sql string) {
				if !strings.Contains(sql, "dead_lettered_at") {
					t.Errorf("candidate query must exclude dead-lettered runs; SQL: %s", sql)
				}
			},
		},
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:   `DELETE FROM "check_works"`,
			Write: true,
			Check: func(sql string) {
				if !strings.Contains(sql, "dead_lettered_at IS NULL") {
					t.Errorf("check_works delete must preserve dead letters; SQL: %s", sql)
				}
			},
		},
		dbtest.Step{SQL: `DELETE FROM "checker_runs"`, Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	_, err := deleteOldCheckerRuns(context.Background(), db, time.Now())
	if err != nil {
		t.Fatalf("deleteOldCheckerRuns returned an error: %v", err)
	}
}
