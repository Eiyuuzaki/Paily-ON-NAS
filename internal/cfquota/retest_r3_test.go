package cfquota

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Reaudit3 M1: an account that exhausts daily and recovers at UTC
// midnight is re-enqueued every ~24h. Refreshing its queued-at stamp on
// re-enqueue kept its age permanently under the TTL, so a legacy
// checker that never consumes forced a full retest forever. The stamp
// must run from first enqueue; the generation still bumps.
func TestStoreRetestReenqueueKeepsFirstStampSQLite(t *testing.T) {
	db := newRetestSQLite(t)
	account := uuid.New()
	insertRetestConfig(t, db, RetestKey, account.String())
	old := time.Now().Add(-retestQueueTTL - time.Hour).Unix()
	stamps, err := json.Marshal(map[uuid.UUID]int64{account: old})
	if err != nil {
		t.Fatal(err)
	}
	insertRetestConfig(t, db, RetestQueuedAtKey, string(stamps))

	if err := storeRetest(db, []uuid.UUID{account}); err != nil {
		t.Fatal(err)
	}
	if got := parseQueuedAt(readConfig(t, db, RetestQueuedAtKey))[account]; got != old {
		t.Fatalf("re-enqueue refreshed stamp to %d, want first-enqueue %d", got, old)
	}
	// And the aged entry now actually expires.
	if err := pruneExpiredRetest(db, time.Now()); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, "")
}

// Corrupt queued-at state is salvaged per entry: one bad value must not
// discard (and thus restamp) every other account.
func TestParseQueuedAtSalvagesValidEntries(t *testing.T) {
	good, bad := uuid.New(), uuid.New()
	raw := fmt.Sprintf(`{%q: 12345, %q: "not-a-stamp", "not-a-uuid": 999}`, good, bad)
	got := parseQueuedAt(raw)
	if got[good] != 12345 {
		t.Fatalf("valid stamp lost in salvage: %v", got)
	}
	if _, ok := got[bad]; ok {
		t.Fatalf("corrupt stamp kept: %v", got)
	}
	if got := parseQueuedAt(`["not","an","object"]`); len(got) != 0 {
		t.Fatalf("non-object state = %v, want empty", got)
	}
}

// A future stamp (clock stepped backwards) is clamped to now instead of
// keeping the entry unexpirable until the wall clock catches up; the
// entry itself is kept with a full TTL from the clamp.
func TestPruneClampsFutureStampSQLite(t *testing.T) {
	db := newRetestSQLite(t)
	account := uuid.New()
	insertRetestConfig(t, db, RetestKey, account.String())
	stamps, err := json.Marshal(map[uuid.UUID]int64{
		account: time.Now().Add(72 * time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	insertRetestConfig(t, db, RetestQueuedAtKey, string(stamps))

	if err := pruneExpiredRetest(db, time.Now()); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, account.String())
	stamp := parseQueuedAt(readConfig(t, db, RetestQueuedAtKey))[account]
	if stamp > time.Now().Unix() || time.Since(time.Unix(stamp, 0)) > time.Minute {
		t.Fatalf("future stamp not clamped: %d", stamp)
	}
}

// Expired entries are filtered from the delivery snapshot up front, and
// an empty-targets claim still prunes the persisted queue.
func TestFilterExpiredAndEmptyTargetsPruneSQLite(t *testing.T) {
	expired, fresh, unstamped := uuid.New(), uuid.New(), uuid.New()
	now := time.Now()
	stamps, err := json.Marshal(map[uuid.UUID]int64{
		expired: now.Add(-retestQueueTTL - time.Hour).Unix(),
		fresh:   now.Add(-time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := formatIDs(map[uuid.UUID]struct{}{expired: {}, fresh: {}, unstamped: {}})
	want := formatIDs(map[uuid.UUID]struct{}{fresh: {}, unstamped: {}})
	if got := FilterExpiredRetest(snapshot, string(stamps), now); got != want {
		t.Fatalf("FilterExpiredRetest = %q, want %q", got, want)
	}

	db := newRetestSQLite(t)
	insertRetestConfig(t, db, RetestKey, snapshot)
	insertRetestConfig(t, db, RetestQueuedAtKey, string(stamps))
	if err := ClaimRetest(db, "edge", uuid.New(), map[uuid.UUID][]uuid.UUID{}, nil); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, want)
}

// Consuming an account drops its stamp in the same transaction instead
// of leaving an orphan for the next prune.
func TestConsumeRetestClearsStampSQLite(t *testing.T) {
	db := newRetestSQLite(t)
	account, node, run := uuid.New(), uuid.New(), uuid.New()
	seedRetestV2Account(t, db, account, node)
	insertRetestConfig(t, db, RetestKey, account.String())
	stamps, err := json.Marshal(map[uuid.UUID]int64{account: time.Now().Unix()})
	if err != nil {
		t.Fatal(err)
	}
	insertRetestConfig(t, db, RetestQueuedAtKey, string(stamps))

	targets := map[uuid.UUID][]uuid.UUID{account: {node}}
	if err := ClaimRetest(db, "edge", run, targets, nil); err != nil {
		t.Fatal(err)
	}
	if err := ConsumeRetest(db, "edge", run, []uuid.UUID{node}); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, "")
	if got := parseQueuedAt(readConfig(t, db, RetestQueuedAtKey)); len(got) != 0 {
		t.Fatalf("orphan stamps after consume: %v", got)
	}
}
