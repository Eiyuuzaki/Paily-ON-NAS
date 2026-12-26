package cfquota

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
)

func TestRetestGenerationProtectsLaterRecoverySQLite(t *testing.T) {
	db := newRetestSQLite(t)
	account, node := uuid.New(), uuid.New()
	seedRetestV2Account(t, db, account, node)

	if err := storeRetest(db, []uuid.UUID{account}); err != nil {
		t.Fatal(err)
	}
	gens1 := RetestGenerations(readConfig(t, db, RetestGenerationsKey))
	run1 := uuid.New()
	targets := map[uuid.UUID][]uuid.UUID{account: {node}}
	if err := ClaimRetest(db, "edge", run1, targets, gens1); err != nil {
		t.Fatal(err)
	}

	if err := storeRetest(db, []uuid.UUID{account}); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, account.String())

	if err := ConsumeRetest(db, "edge", run1, []uuid.UUID{node}); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, account.String())
	checkRetestV2Config(t, db, RetestClaimKey("edge"), "")

	gens2 := RetestGenerations(readConfig(t, db, RetestGenerationsKey))
	run2 := uuid.New()
	if err := ClaimRetest(db, "edge", run2, targets, gens2); err != nil {
		t.Fatal(err)
	}
	if err := ConsumeRetest(db, "edge", run2, []uuid.UUID{node}); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, "")
}

func TestRetestLegacyV2ClaimCannotConsumeAdvancedGenerationSQLite(t *testing.T) {
	db := newRetestSQLite(t)
	account, node, run := uuid.New(), uuid.New(), uuid.New()
	seedRetestV2Account(t, db, account, node)

	insertRetestConfig(t, db, RetestKey, account.String())
	insertRetestConfig(t, db, RetestGenerationsKey, fmt.Sprintf(`{%q:1}`, account.String()))
	insertRetestConfig(t, db, RetestClaimKey("edge"), fmt.Sprintf(
		`{"v":2,"run":%q,"targets":{%q:[%q]}}`,
		run.String(), account.String(), node.String(),
	))

	if err := ConsumeRetest(db, "edge", run, []uuid.UUID{node}); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, account.String())
	checkRetestV2Config(t, db, RetestClaimKey("edge"), "")

	gens := RetestGenerations(readConfig(t, db, RetestGenerationsKey))
	newRun := uuid.New()
	if err := ClaimRetest(db, "edge", newRun, map[uuid.UUID][]uuid.UUID{account: {node}}, gens); err != nil {
		t.Fatal(err)
	}
	if err := ConsumeRetest(db, "edge", newRun, []uuid.UUID{node}); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, "")
}
