package cfquota

import (
	"encoding/json"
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

func retestV2JSON(t *testing.T, runID uuid.UUID, targets map[uuid.UUID][]uuid.UUID) string {
	t.Helper()
	raw, err := json.Marshal(retestClaim{Version: 2, Run: runID, Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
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
func TestRetestTargetsSeedsUndeliveredAccounts(t *testing.T) {
	deliveredAccount := uuid.New()
	undeliveredA := uuid.New()
	undeliveredB := uuid.New()
	outsideAccount := uuid.New()
	nodeID := uuid.New()

	snapshot := deliveredAccount.String() + "," + undeliveredA.String() + "," + undeliveredB.String()
	targets := RetestTargets(snapshot, map[uuid.UUID][]uuid.UUID{
		deliveredAccount: {nodeID},
		outsideAccount:   {uuid.New()},
	})
	if len(targets) != 3 {
		t.Fatalf("RetestTargets returned %d accounts, want 3", len(targets))
	}
	if nodes := targets[deliveredAccount]; len(nodes) != 1 || nodes[0] != nodeID {
		t.Fatalf("delivered targets = %v, want [%s]", nodes, nodeID)
	}
	for _, accountID := range []uuid.UUID{undeliveredA, undeliveredB} {
		nodes, ok := targets[accountID]
		if !ok || nodes == nil || len(nodes) != 0 {
			t.Fatalf("targets[%s] = %v (present %t), want a non-nil empty slice", accountID, nodes, ok)
		}
	}
	if _, ok := targets[outsideAccount]; ok {
		t.Fatal("RetestTargets included an account outside the snapshot")
	}
}

func TestConsumeRetestPreservesPostSnapshotAppend(t *testing.T) {
	first := uuid.New()
	later := uuid.New()
	node := uuid.New()
	runID := uuid.New()
	claim := retestV2JSON(t, runID, map[uuid.UUID][]uuid.UUID{first: {node}})
	claimKey := RetestClaimKey("edge")
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		lockedRetestStep(t, claimKey, []dbtest.Row{{claim}}),
		lockedRetestStep(t, RetestKey, []dbtest.Row{{
			first.String() + "," + later.String() + "," + later.String(),
		}}),
		dbtest.Step{
			SQL: "SELECT a.id FROM cf_accounts", Columns: "id",
			Rows: []dbtest.Row{{first.String()}},
		},
		lockedRetestStep(t, RetestGenerationsKey, nil),
		lockedRetestStep(t, RetestQueuedAtKey, nil),
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
		},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
		},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	if err := ConsumeRetest(db, "edge", runID, []uuid.UUID{node}); err != nil {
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
	runID := uuid.New()
	claim := retestV2JSON(t, runID, map[uuid.UUID][]uuid.UUID{
		tested:   {node},
		untested: {uuid.New()},
		deleted:  {uuid.New()},
		nodeLess: {uuid.New()},
	})
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		lockedRetestStep(t, RetestClaimKey("edge"), []dbtest.Row{{claim}}),
		lockedRetestStep(t, RetestKey, []dbtest.Row{{snapshot + "," + later.String()}}),
		dbtest.Step{
			SQL: "SELECT a.id FROM cf_accounts", Columns: "id",
			Rows: []dbtest.Row{{tested.String()}, {untested.String()}},
		},
		lockedRetestStep(t, RetestGenerationsKey, nil),
		lockedRetestStep(t, RetestQueuedAtKey, nil),
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
		},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
		},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	if err := ConsumeRetest(db, "edge", runID, []uuid.UUID{node}); err != nil {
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
			if err := ConsumeRetest(db, "", uuid.New(), []uuid.UUID{uuid.New()}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConsumeRetestMissingQueueOnlyClearsClaim(t *testing.T) {
	runID := uuid.New()
	claim := retestV2JSON(t, runID, map[uuid.UUID][]uuid.UUID{uuid.New(): {uuid.New()}})
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		lockedRetestStep(t, RetestClaimKey("edge"), []dbtest.Row{{claim}}),
		lockedRetestStep(t, RetestKey, nil),
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
		},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	if err := ConsumeRetest(db, "edge", runID, nil); err != nil {
		t.Fatal(err)
	}
}

func TestConsumeRetestFailureRollsBackClaimAndQueueTogether(t *testing.T) {
	account := uuid.NewString()
	runID := uuid.New()
	node := uuid.New()
	claim := retestV2JSON(t, runID, map[uuid.UUID][]uuid.UUID{uuid.MustParse(account): {node}})
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		lockedRetestStep(t, RetestClaimKey("edge"), []dbtest.Row{{claim}}),
		lockedRetestStep(t, RetestKey, []dbtest.Row{{account}}),
		dbtest.Step{SQL: "SELECT a.id FROM cf_accounts", Columns: "id"},
		lockedRetestStep(t, RetestGenerationsKey, nil),
		lockedRetestStep(t, RetestQueuedAtKey, nil),
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
		},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true, Err: dbtest.ErrRead,
		},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)

	if err := ConsumeRetest(db, "edge", runID, []uuid.UUID{node}); !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("claim-clear failure was swallowed: %v", err)
	}
}

func TestClaimRetestOverwritesEmptySnapshotAndDefaultsTag(t *testing.T) {
	for _, targets := range []map[uuid.UUID][]uuid.UUID{
		{uuid.New(): {uuid.New()}},
		{},
	} {
		// Every delivery first prunes expired queue entries in its own
		// transaction (queue -> queued_at), even with empty targets,
		// then claims.
		steps := []dbtest.Step{
			{SQL: "BEGIN", Write: true},
			lockedRetestStep(t, RetestKey, nil),
			lockedRetestStep(t, RetestQueuedAtKey, nil),
			{SQL: "COMMIT", Write: true},
			{SQL: "INSERT INTO configs", Write: true},
		}
		db := dbtest.Open(t, steps...)
		if err := ClaimRetest(db, "", uuid.New(), targets, nil); err != nil {
			t.Fatal(err)
		}
	}
}

// B-L10: different tags serialize on the shared queue row. The second
// transaction reads the first transaction's reduced value, not its old claim.
func TestConsumeRetestSuccessiveTagsUseCurrentQueue(t *testing.T) {
	account := uuid.NewString()
	later := uuid.NewString()
	runID := uuid.New()
	node := uuid.New()
	claim := retestV2JSON(t, runID, map[uuid.UUID][]uuid.UUID{uuid.MustParse(account): {node}})
	var steps []dbtest.Step
	for i, tag := range []string{"first", "second"} {
		current := later
		if i == 0 {
			current = account + "," + later
		}
		steps = append(steps,
			dbtest.Step{SQL: "BEGIN", Write: true},
			lockedRetestStep(t, RetestClaimKey(tag), []dbtest.Row{{claim}}),
			lockedRetestStep(t, RetestKey, []dbtest.Row{{current}}),
			dbtest.Step{SQL: "SELECT a.id FROM cf_accounts", Columns: "id"},
			lockedRetestStep(t, RetestGenerationsKey, nil),
			lockedRetestStep(t, RetestQueuedAtKey, nil),
			dbtest.Step{
				SQL: "UPDATE configs", Write: true,
			},
			dbtest.Step{
				SQL: "UPDATE configs", Write: true,
			},
			dbtest.Step{SQL: "COMMIT", Write: true},
		)
	}
	db := dbtest.Open(t, steps...)
	for _, tag := range []string{"first", "second"} {
		if err := ConsumeRetest(db, tag, runID, []uuid.UUID{node}); err != nil {
			t.Fatal(err)
		}
	}
}

// F1-14: storeRetest writes the deduplicated union; a second store of an
// already-queued account does not grow the value.
func TestStoreRetestDeduplicatesUnion(t *testing.T) {
	a := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	b := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	c := uuid.MustParse("00000000-0000-0000-0000-000000000003")

	existing := a.String() + "," + b.String()
	merged := a.String() + "," + b.String() + "," + c.String()

	noConcat := func(sql string) {
		if strings.Contains(sql, "concat_ws") {
			t.Fatalf("storeRetest still uses concat_ws: %s", sql)
		}
	}
	db := dbtest.Open(t,
		lockedRetestStep(t, RetestKey, []dbtest.Row{{existing}}),
		lockedRetestStep(t, RetestGenerationsKey, nil),
		lockedRetestStep(t, RetestQueuedAtKey, nil),
		dbtest.Step{SQL: "INSERT INTO configs", Write: true, Check: noConcat},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true, Check: noConcat},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true, Check: noConcat},
		lockedRetestStep(t, RetestKey, []dbtest.Row{{merged}}),
		lockedRetestStep(t, RetestGenerationsKey, []dbtest.Row{{`{"` + b.String() + `":1,"` + c.String() + `":1}`}}),
		lockedRetestStep(t, RetestQueuedAtKey, nil),
		dbtest.Step{SQL: "INSERT INTO configs", Write: true, Check: noConcat},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true, Check: noConcat},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true, Check: noConcat},
	)

	if err := storeRetest(db, []uuid.UUID{b, c}); err != nil {
		t.Fatalf("first storeRetest: %v", err)
	}
	if err := storeRetest(db, []uuid.UUID{c}); err != nil {
		t.Fatalf("second storeRetest: %v", err)
	}
}
