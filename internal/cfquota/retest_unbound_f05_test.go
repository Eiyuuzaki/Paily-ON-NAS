package cfquota

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// F05: an unbound (no run id) delivery must neither overwrite a bound
// claim awaiting its POST nor be consumable by a later run; a stored
// unbound claim from before this rule is likewise never consumed.
func TestRetestUnboundClaimNeverConsumesSQLite(t *testing.T) {
	db := newRetestSQLite(t)
	account, node := uuid.New(), uuid.New()
	seedRetestV2Account(t, db, account, node)
	insertRetestConfig(t, db, RetestKey, account.String())
	targets := map[uuid.UUID][]uuid.UUID{account: {node}}
	run := uuid.New()

	// Bound claim recorded; an unbound delivery in between must not
	// replace it, and the bound POST still consumes exactly once.
	if err := ClaimRetest(db, "edge", run, targets, nil); err != nil {
		t.Fatal(err)
	}
	boundClaim := readConfig(t, db, RetestClaimKey("edge"))
	if err := ClaimRetest(db, "edge", uuid.Nil, targets, nil); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestClaimKey("edge"), boundClaim)
	if err := ConsumeRetest(db, "edge", run, []uuid.UUID{node}); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, "")
	checkRetestV2Config(t, db, RetestClaimKey("edge"), "")

	// A pre-existing stored unbound claim (legacy checker era) is not
	// consumed by a bound POST, and the queue entry survives for the
	// next bound round.
	if err := db.Exec("UPDATE configs SET value = ? WHERE key = ?",
		account.String(), RetestKey).Error; err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(retestClaim{
		Version: retestClaimVersion, Run: uuid.Nil, Targets: targets,
		Generations: map[uuid.UUID]uint64{account: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE configs SET value = ? WHERE key = ?",
		string(raw), RetestClaimKey("edge")).Error; err != nil {
		t.Fatal(err)
	}
	if err := ConsumeRetest(db, "edge", uuid.New(), []uuid.UUID{node}); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, account.String())
	checkRetestV2Config(t, db, RetestClaimKey("edge"), string(raw))
}
