package cfquota

import (
	"errors"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func requireRetestRowLock(t *testing.T) func(string) {
	t.Helper()
	return func(query string) {
		if !strings.Contains(query, "FOR UPDATE") {
			t.Fatalf("queue or claim read is not locked: %s", query)
		}
	}
}

func lockedRetestStep(t *testing.T, key string, rows []dbtest.Row) dbtest.Step {
	t.Helper()
	return dbtest.Step{
		SQL:     "SELECT value FROM configs",
		Columns: "value",
		Rows:    rows,
		Args:    dbtest.Row{key},
		Check:   requireRetestRowLock(t),
	}
}

func TestRetestSetDifferencePreservesLaterAccountsAndDeduplicates(t *testing.T) {
	first := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	later := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	other := uuid.MustParse("00000000-0000-0000-0000-000000000003")

	current := first.String() + "," + later.String() + "," +
		later.String() + "," + other.String()
	got := withoutRetestIDs(current, map[uuid.UUID]struct{}{first: {}})
	want := later.String() + "," + other.String()
	if got != want {
		t.Fatalf("queue difference: got %q, want %q", got, want)
	}
}

// B-L10: the old round claimed first, while later was appended before submit.
// Only first may be removed, even though later is visible at consumption time.
func TestConsumeRetestPreservesPostSnapshotAppend(t *testing.T) {
	first := uuid.New()
	later := uuid.New()
	node := uuid.New()
	claimKey := RetestClaimKey("edge")
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		lockedRetestStep(t, claimKey, []dbtest.Row{{first.String()}}),
		lockedRetestStep(t, RetestKey, []dbtest.Row{{
			first.String() + "," + later.String() + "," + later.String(),
		}}),
		dbtest.Step{
			SQL: "SELECT DISTINCT cf_account_id", Columns: "id",
			Rows: []dbtest.Row{{first.String()}},
		},
		dbtest.Step{
			SQL: "SELECT a.id FROM cf_accounts", Columns: "id",
			Rows: []dbtest.Row{{first.String()}},
		},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
			Args: dbtest.Row{later.String(), RetestKey},
		},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
			Args: dbtest.Row{claimKey},
		},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	if err := ConsumeRetest(db, "edge", []uuid.UUID{node}); err != nil {
		t.Fatal(err)
	}
}

// B-L10: a live claimed account not represented in the submitted results must
// remain queued; deleted or node-less accounts cannot ever complete a retest.
func TestConsumeRetestKeepsUntestedAndDropsUnprobeableAccounts(t *testing.T) {
	tested := uuid.New()
	untested := uuid.New()
	deleted := uuid.New()
	nodeLess := uuid.New()
	later := uuid.New()
	node := uuid.New()
	snapshot := strings.Join([]string{
		tested.String(), untested.String(), deleted.String(), nodeLess.String(),
	}, ",")
	want := formatIDs(map[uuid.UUID]struct{}{
		untested: {},
		later:    {},
	})
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		lockedRetestStep(t, RetestClaimKey("edge"), []dbtest.Row{{snapshot}}),
		lockedRetestStep(t, RetestKey, []dbtest.Row{{snapshot + "," + later.String()}}),
		dbtest.Step{
			SQL: "SELECT DISTINCT cf_account_id", Columns: "id",
			Rows: []dbtest.Row{{tested.String()}},
		},
		dbtest.Step{
			SQL: "SELECT a.id FROM cf_accounts", Columns: "id",
			Rows: []dbtest.Row{{tested.String()}, {untested.String()}},
		},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
			Args: dbtest.Row{want, RetestKey},
		},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
			Args: dbtest.Row{RetestClaimKey("edge")},
		},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	if err := ConsumeRetest(db, "edge", []uuid.UUID{node}); err != nil {
		t.Fatal(err)
	}
}

func TestConsumeRetestWithoutClaimDoesNotReadQueue(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows []dbtest.Row
	}{
		{"missing", nil},
		{"empty", []dbtest.Row{{""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := dbtest.Open(t,
				dbtest.Step{SQL: "BEGIN", Write: true},
				lockedRetestStep(t, RetestClaimKey(""), tc.rows),
				dbtest.Step{SQL: "COMMIT", Write: true},
			)
			if err := ConsumeRetest(db, "", []uuid.UUID{uuid.New()}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConsumeRetestMissingQueueOnlyClearsClaim(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		lockedRetestStep(t, RetestClaimKey("edge"), []dbtest.Row{{uuid.NewString()}}),
		lockedRetestStep(t, RetestKey, nil),
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
			Args: dbtest.Row{RetestClaimKey("edge")},
		},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	if err := ConsumeRetest(db, "edge", nil); err != nil {
		t.Fatal(err)
	}
}

func TestConsumeRetestFailureRollsBackClaimAndQueueTogether(t *testing.T) {
	account := uuid.NewString()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		lockedRetestStep(t, RetestClaimKey("edge"), []dbtest.Row{{account}}),
		lockedRetestStep(t, RetestKey, []dbtest.Row{{account}}),
		dbtest.Step{SQL: "SELECT a.id FROM cf_accounts", Columns: "id"},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
			Args: dbtest.Row{"", RetestKey},
		},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
			Args: dbtest.Row{RetestClaimKey("edge")}, Err: dbtest.ErrRead,
		},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)

	if err := ConsumeRetest(db, "edge", nil); !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("claim-clear failure was swallowed: %v", err)
	}
}

func TestClaimRetestOverwritesEmptySnapshotAndDefaultsTag(t *testing.T) {
	for _, snapshot := range []string{uuid.NewString(), ""} {
		db := dbtest.Open(t, dbtest.Step{
			SQL: "INSERT INTO configs", Write: true,
			Args: dbtest.Row{"cf_retest_claim_default", snapshot},
		})
		if err := ClaimRetest(db, "", snapshot); err != nil {
			t.Fatal(err)
		}
	}
}

// B-L10: different tags serialize on the shared queue row. The second
// transaction reads the first transaction's reduced value, not its old claim.
func TestConsumeRetestSuccessiveTagsUseCurrentQueue(t *testing.T) {
	account := uuid.NewString()
	later := uuid.NewString()
	var steps []dbtest.Step
	for i, tag := range []string{"first", "second"} {
		current := later
		if i == 0 {
			current = account + "," + later
		}
		steps = append(steps,
			dbtest.Step{SQL: "BEGIN", Write: true},
			lockedRetestStep(t, RetestClaimKey(tag), []dbtest.Row{{account}}),
			lockedRetestStep(t, RetestKey, []dbtest.Row{{current}}),
			dbtest.Step{SQL: "SELECT a.id FROM cf_accounts", Columns: "id"},
			dbtest.Step{
				SQL: "UPDATE configs", Write: true,
				Args: dbtest.Row{later, RetestKey},
			},
			dbtest.Step{
				SQL: "UPDATE configs", Write: true,
				Args: dbtest.Row{RetestClaimKey(tag)},
			},
			dbtest.Step{SQL: "COMMIT", Write: true},
		)
	}
	db := dbtest.Open(t, steps...)
	for _, tag := range []string{"first", "second"} {
		if err := ConsumeRetest(db, tag, nil); err != nil {
			t.Fatal(err)
		}
	}
}
