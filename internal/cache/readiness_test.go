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
