package cache

import (
	"math"
	"testing"

	"github.com/google/uuid"
)

// R11/A8: one non-entry-only per-tag copy makes the global entry a full
// exit; only unanimous entry-only copies stay entry-only.
func TestMergeGlobalChainEntryOnlyAcrossTags(t *testing.T) {
	id := uuid.New()
	mk := func(entryOnly bool) *NodeCacheEntry {
		return &NodeCacheEntry{ID: id, Region: "HK", Score: 0.5, ChainEntryOnly: entryOnly}
	}
	tags := map[string]struct{}{"alpha": {}, "zeta": {}}
	merge := func(alpha, zeta *NodeCacheEntry) *NodeCacheEntry {
		return mergeGlobal(map[string]*tagSubCache{
			"alpha": {entries: map[uuid.UUID]*NodeCacheEntry{id: alpha}},
			"zeta":  {entries: map[uuid.UUID]*NodeCacheEntry{id: zeta}},
		}, tags, nil).entries[id]
	}
	if got := merge(mk(true), mk(false)); got.ChainEntryOnly {
		t.Fatal("global entry must not be entry-only when one tag admits it as a full exit")
	}
	if got := merge(mk(false), mk(true)); got.ChainEntryOnly {
		t.Fatal("global entry must not be entry-only regardless of tag order")
	}
	if got := merge(mk(true), mk(true)); !got.ChainEntryOnly {
		t.Fatal("unanimous entry-only copies must stay entry-only")
	}
}

// R11/A9: absurd refresh hours clamp instead of overflowing Duration.
func TestClampSpeedRefreshHours(t *testing.T) {
	cases := []struct{ in, want int }{
		{0, 168},
		{-5, 168},
		{168, 168},
		{24 * 365 * 5, 24 * 365 * 5},
		{24*365*5 + 1, 24 * 365 * 5},
		{math.MaxInt, 24 * 365 * 5},
	}
	for _, c := range cases {
		if got := clampSpeedRefreshHours(c.in); got != c.want {
			t.Errorf("clampSpeedRefreshHours(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}
