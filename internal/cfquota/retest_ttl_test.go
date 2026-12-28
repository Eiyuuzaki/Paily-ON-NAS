package cfquota

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Legacy unbound deliveries never consume the queue (F05); the queue TTL
// is the self-heal: entries older than retestQueueTTL are dropped on the
// next delivery instead of forcing a full retest every round forever.
func TestRetestQueueTTLExpiresUnconsumedSQLite(t *testing.T) {
	db := newRetestSQLite(t)
	expired, fresh, unstamped := uuid.New(), uuid.New(), uuid.New()
	node := uuid.New()
	for _, account := range []uuid.UUID{expired, fresh, unstamped} {
		seedRetestV2Account(t, db, account)
	}
	insertRetestConfig(t, db, RetestKey, formatIDs(map[uuid.UUID]struct{}{
		expired: {}, fresh: {}, unstamped: {},
	}))
	now := time.Now()
	stamps, err := json.Marshal(map[uuid.UUID]int64{
		expired: now.Add(-retestQueueTTL - time.Hour).Unix(),
		fresh:   now.Add(-time.Hour).Unix(),
		// unstamped: queued before the TTL existed.
	})
	if err != nil {
		t.Fatal(err)
	}
	insertRetestConfig(t, db, RetestQueuedAtKey, string(stamps))

	targets := map[uuid.UUID][]uuid.UUID{
		expired: {node}, fresh: {node}, unstamped: {node},
	}
	// Unbound (legacy) delivery: no claim recorded, but prune still runs.
	if err := ClaimRetest(db, "edge", uuid.Nil, targets, nil); err != nil {
		t.Fatal(err)
	}
	wantQueue := formatIDs(map[uuid.UUID]struct{}{fresh: {}, unstamped: {}})
	checkRetestV2Config(t, db, RetestKey, wantQueue)
	checkRetestV2Config(t, db, RetestClaimKey("edge"), "")

	// The unstamped entry was stamped at first sighting, not dropped,
	// and the expired entry's stamp is gone.
	got := parseQueuedAt(readConfig(t, db, RetestQueuedAtKey))
	if _, ok := got[expired]; ok {
		t.Fatal("expired account kept its queued-at stamp")
	}
	if stamp, ok := got[unstamped]; !ok || time.Since(time.Unix(stamp, 0)) > time.Minute {
		t.Fatalf("unstamped entry stamp = %d (present %t), want ~now", stamp, ok)
	}
	if stamp := got[fresh]; time.Since(time.Unix(stamp, 0)) < 30*time.Minute {
		t.Fatalf("fresh entry was restamped to %d; its TTL must keep running", stamp)
	}
}

// Enqueue stamps a new entry; an orphan stamp left by a previously
// consumed entry is not inherited (the account is not queued here).
func TestStoreRetestStampsQueuedAtSQLite(t *testing.T) {
	db := newRetestSQLite(t)
	account := uuid.New()
	insertRetestConfig(t, db, RetestKey, "")
	old, err := json.Marshal(map[uuid.UUID]int64{
		account: time.Now().Add(-retestQueueTTL - time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	insertRetestConfig(t, db, RetestQueuedAtKey, string(old))

	if err := storeRetest(db, []uuid.UUID{account}); err != nil {
		t.Fatal(err)
	}
	stamp := parseQueuedAt(readConfig(t, db, RetestQueuedAtKey))[account]
	if time.Since(time.Unix(stamp, 0)) > time.Minute {
		t.Fatalf("enqueue inherited orphan stamp %d, want fresh stamp", stamp)
	}
	// And the freshly stamped entry survives the next prune.
	if err := pruneExpiredRetest(db, time.Now()); err != nil {
		t.Fatal(err)
	}
	checkRetestV2Config(t, db, RetestKey, account.String())
}
