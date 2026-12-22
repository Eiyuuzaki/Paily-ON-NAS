package distribution

import (
	"context"
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// R11/A3: the self-built floor applies exactly, even above OtherMinScore.
func TestApplyOtherScoreFloorSelfBuiltExact(t *testing.T) {
	entry := func(origin string, score float64) *cache.NodeCacheEntry {
		return &cache.NodeCacheEntry{Origin: origin, Score: score}
	}
	cases := []struct {
		name    string
		sel     selectionConfig
		in      []*cache.NodeCacheEntry
		wantLen int
	}{
		{
			name:    "self-built below other floor but above self floor kept",
			sel:     selectionConfig{OtherMinScore: 0.70, SelfBuiltMinScore: 0.35},
			in:      []*cache.NodeCacheEntry{entry("self-built", 0.40)},
			wantLen: 1,
		},
		{
			name:    "self-built above other floor but below raised self floor dropped",
			sel:     selectionConfig{OtherMinScore: 0.30, SelfBuiltMinScore: 0.60},
			in:      []*cache.NodeCacheEntry{entry("self-built", 0.50)},
			wantLen: 0,
		},
		{
			name:    "self floor zero disables it",
			sel:     selectionConfig{OtherMinScore: 0.70, SelfBuiltMinScore: 0},
			in:      []*cache.NodeCacheEntry{entry("self-built", 0.01)},
			wantLen: 1,
		},
		{
			name:    "third-party still uses other floor",
			sel:     selectionConfig{OtherMinScore: 0.70, SelfBuiltMinScore: 0.35},
			in:      []*cache.NodeCacheEntry{entry("airport", 0.40)},
			wantLen: 0,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sel := c.sel
			if got := applyOtherScoreFloor(&sel, c.in, false); len(got) != c.wantLen {
				t.Fatalf("kept %d entries, want %d", len(got), c.wantLen)
			}
		})
	}
}

// R11/A7: a failed first config load backs off instead of retrying the DB
// on every request. The dbtest script has exactly one step: a second query
// would fail the test as an unexpected operation.
func TestConfigSnapshotFirstLoadFailureBacksOff(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{SQL: "configs", Err: dbtest.ErrRead})
	h := &Handler{db: db}
	if _, _, err := h.configSnapshot(context.Background()); !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("first snapshot error = %v, want injected read failure", err)
	}
	if _, _, err := h.configSnapshot(context.Background()); !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("backoff snapshot error = %v, want stored failure", err)
	}
}

// R11/A3 follow-up: regionAlreadyServed must use the exact self-built
// floor too — a self-built entry above OtherMinScore but below a raised
// SelfBuiltMinScore will be dropped by the floor pass, so it cannot count
// the region as already served.
func TestRegionAlreadyServedSelfBuiltExactFloor(t *testing.T) {
	sel := selectionConfig{OtherMinScore: 0.30, SelfBuiltMinScore: 0.60}
	below := &cache.NodeCacheEntry{Origin: "self-built", Score: 0.50}
	if regionAlreadyServed(&sel, []*cache.NodeCacheEntry{below}, "short", 16) {
		t.Fatal("self-built entry below raised self floor counted region as served")
	}
	above := &cache.NodeCacheEntry{Origin: "self-built", Score: 0.65}
	if !regionAlreadyServed(&sel, []*cache.NodeCacheEntry{above}, "short", 16) {
		t.Fatal("self-built entry above raised self floor should serve the region")
	}
}
