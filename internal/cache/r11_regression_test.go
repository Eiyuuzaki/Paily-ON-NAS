package cache

import (
	"math"
	"testing"
	"time"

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

// R11/A9: speed evidence window has a 7d floor and clamps before overflow.
func TestSpeedEvidenceWindow(t *testing.T) {
	const day = 24 * time.Hour
	cases := []struct {
		in   int
		want time.Duration
	}{
		{0, 7 * day},
		{-5, 7 * day},
		{math.MinInt, 7 * day},
		{24, 7 * day},
		{84, 7 * day},
		{85, 170 * time.Hour},
		{168, 336 * time.Hour},
		{24 * 365 * 5, 2 * 24 * 365 * 5 * time.Hour},
		{24*365*5 + 1, 2 * 24 * 365 * 5 * time.Hour},
		{math.MaxInt, 2 * 24 * 365 * 5 * time.Hour},
	}
	for _, c := range cases {
		if got := speedEvidenceWindow(c.in); got != c.want {
			t.Errorf("speedEvidenceWindow(%d) = %v, want %v", c.in, got, c.want)
		}
	}
}
