package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

// A region gets one sub-floor fallback, not one per security bucket. A
// self-built survivor must use the same effective floor as the floor pass.
func TestRegionQuotaUsesFinalSurvivors(t *testing.T) {
	SetOtherMinScore(0.70)
	SetOtherFallbackMin(0.35)
	t.Cleanup(func() {
		SetOtherMinScore(DefaultOtherMinScore)
		SetOtherFallbackMin(DefaultOtherFallbackMin)
	})
	tests := []struct {
		name       string
		otherMax   int
		secure     float64
		skip       float64
		skipOrigin string
		wantSkip   bool
	}{
		{name: "secure clears floor", otherMax: 16, secure: 0.90, skip: 0.50},
		{name: "secure keep one", otherMax: 16, secure: 0.55, skip: 0.50},
		{name: "secure below fallback", otherMax: 16, secure: 0.20, skip: 0.50, wantSkip: true},
		{
			name: "self built skip clears its floor", otherMax: 16, secure: 0.50, skip: 0.50,
			skipOrigin: "self-built", wantSkip: true,
		},
		{name: "third party skip does not clear floor", otherMax: 16, secure: 0.50, skip: 0.50},
		{name: "no topup slot secure keep one", otherMax: 0, secure: 0.50, skip: 0.90},
		{name: "no topup slot secure clears floor", otherMax: 0, secure: 0.90, skip: 0.90},
		{name: "topup slot skip clears floor", otherMax: 16, secure: 0.50, skip: 0.90, wantSkip: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sel := *currentSelection()
			sel.SelfBuiltMinScore = 0.35

			secure := bucketEntry(t, "secure-HK", "192.0.2.71", false, tt.secure)
			skip := bucketEntry(t, "skip-HK", "192.0.2.72", true, tt.skip)
			skip.Origin = tt.skipOrigin
			skip.SourcePriority = 0

			got := SelectRegionQuota(
				[]*cache.NodeCacheEntry{secure, skip}, &sel,
				"all", 4, tt.otherMax, 0, true, false, "short",
			)
			want := secure
			if tt.wantSkip {
				want = skip
			}
			if len(got) != 1 || got[0].Entry != want {
				var shipped []string
				for _, sn := range got {
					shipped = append(shipped, sn.Entry.Server)
				}
				t.Fatalf("shipped %v, want only %s", shipped, want.Server)
			}
		})
	}
}

func TestRegionAlreadyServedNeedsTopupSlot(t *testing.T) {
	sel := *currentSelection()
	sel.OtherMinScore = 0.70
	skip := bucketEntry(t, "skip-HK", "192.0.2.72", true, 0.90)

	for _, otherMax := range []int{0, -1} {
		if regionAlreadyServed(&sel, []*cache.NodeCacheEntry{skip}, "short", otherMax) {
			t.Fatalf("otherMax=%d: self-signed bucket cannot ship without a topup slot", otherMax)
		}
	}
}

func TestSelectionSkipsUnrenderableEntriesBeforeQuota(t *testing.T) {
	tests := []struct {
		name      string
		badServer string
	}{
		{name: "different server", badServer: "192.0.2.82"},
		{name: "same server", badServer: "192.0.2.81"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			good := bucketEntry(t, "secure-HK", "192.0.2.81", false, 0.90)
			bad := *good
			bad.ProxyNode = nil
			bad.Server = tt.badServer
			bad.Score = 1.0
			candidates := []*cache.NodeCacheEntry{nil, &bad, good}

			sel := *currentSelection()
			sel.OtherMinScore = 0.70
			sel.FallbackMin = 0.35
			sel.SameServerDedup = true

			got := SelectRegionQuota(candidates, &sel, "all", 4, 1, 0, true, false, "short")
			if len(got) != 1 || got[0].Entry != good {
				t.Fatalf("region quota must ship the renderable entry, got %v", got)
			}

			legacy := SelectWithPreset(candidates, 1, "all", 0.6)
			if len(legacy) != 1 || legacy[0].Entry != good {
				t.Fatalf("legacy selector must ship the renderable entry, got %v", legacy)
			}

			// Filtering must not rewrite a cache-owned candidate slice.
			if candidates[0] != nil || candidates[1] != &bad || candidates[2] != good {
				t.Fatal("selection mutated the input candidate slice")
			}
		})
	}
}

func TestSelectionWithOnlyUnrenderableEntries(t *testing.T) {
	candidates := []*cache.NodeCacheEntry{nil, {Region: "HK", Score: 1}}
	if got := SelectWithPreset(candidates, 1, "all", 0.6); len(got) != 0 {
		t.Fatalf("legacy selector returned %d unrenderable entries", len(got))
	}
	if got := SelectRegionQuota(candidates, currentSelection(), "all", 4, 1, 0, true, false, "short"); len(got) != 0 {
		t.Fatalf("region quota returned %d unrenderable entries", len(got))
	}
}
