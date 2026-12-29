package cache

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSnapshotReadinessSurvivesFailedRefresh(t *testing.T) {
	c := &AliveCache{}
	if c.Ready() {
		t.Fatal("cold cache is ready")
	}
	// A first snapshot that is empty is not ready: it cannot be told apart
	// from a cold start whose nodes all aged out during downtime, and
	// serving it would overwrite clients' last working subscription.
	c.swap(map[string]*tagSubCache{"": {entries: map[uuid.UUID]*NodeCacheEntry{}}})
	if c.Ready() {
		t.Fatal("first empty snapshot is ready")
	}
	id := uuid.New()
	c.swap(map[string]*tagSubCache{"": {entries: map[uuid.UUID]*NodeCacheEntry{id: {ID: id}}}})
	if !c.Ready() {
		t.Fatal("non-empty snapshot is not ready")
	}
	// Once a non-empty snapshot has been seen, a later genuine empty pool
	// is ready (steady-state empty subscription stays a 200).
	c.swap(map[string]*tagSubCache{"": {entries: map[uuid.UUID]*NodeCacheEntry{}}})
	if !c.Ready() {
		t.Fatal("genuine empty pool after a non-empty snapshot is not ready")
	}
	c.status.Failures++
	if !c.Ready() || !c.Status().Stale {
		t.Fatal("a stale snapshot must remain available")
	}
	// Past the age cap the snapshot stops being served at all.
	old := time.Now().UTC().Add(-snapshotMaxAge - time.Minute)
	c.status.LastSuccess = &old
	if c.Ready() {
		t.Fatal("snapshot older than the age cap is ready")
	}
}

func TestDistributionSelectionUnionsAndExpires(t *testing.T) {
	c := &AliveCache{}
	a, b := uuid.New(), uuid.New()
	c.RecordDistributionSelection(map[uuid.UUID]struct{}{a: {}})
	// A narrow later response must not evict the earlier set.
	c.RecordDistributionSelection(map[uuid.UUID]struct{}{b: {}})
	c.RecordDistributionSelection(map[uuid.UUID]struct{}{})
	got := c.DistributionSelection()
	if len(got) != 2 {
		t.Fatalf("served set = %v, want union of both responses", got)
	}
	c.distSelected[a] = time.Now().UTC().Add(-servedSelectionTTL - time.Minute)
	got = c.DistributionSelection()
	if _, ok := got[a]; ok || len(got) != 1 {
		t.Fatalf("expired entry still served: %v", got)
	}
}

// A pool that stays empty past the grace period (and a second successful
// rebuild) is genuinely empty and becomes ready: a fresh install must
// not 503 forever (reaudit5 cross-review M3). Inside the grace period it
// reports ReadinessEmptyGrace with time remaining.
func TestEmptyPoolGracePeriod(t *testing.T) {
	c := &AliveCache{}
	empty := map[string]*tagSubCache{"": {entries: map[uuid.UUID]*NodeCacheEntry{}}}
	c.swap(empty)
	if state, left := c.Readiness(); state != ReadinessEmptyGrace || left <= 0 {
		t.Fatalf("first empty snapshot: state=%v left=%v, want EmptyGrace with time left", state, left)
	}
	// Grace elapsed but only one successful rebuild so far: still grace.
	c.firstSuccessAt = time.Now().Add(-emptyPoolGrace - time.Minute)
	if c.Ready() {
		t.Fatal("empty pool ready after grace but only one rebuild")
	}
	// Second successful rebuild, still empty, grace elapsed: ready.
	c.swap(empty)
	if !c.Ready() {
		t.Fatal("genuinely empty pool after grace period is not ready")
	}
	// Staleness still wins over the grace exit.
	old := time.Now().UTC().Add(-snapshotMaxAge - time.Minute)
	c.status.LastSuccess = &old
	if state, _ := c.Readiness(); state != ReadinessCold {
		t.Fatalf("stale empty pool: state=%v, want Cold", state)
	}
}
