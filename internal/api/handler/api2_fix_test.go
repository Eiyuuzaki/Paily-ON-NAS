package handler

import "testing"

// Audit 7-4: an absurd page must yield the empty tail range, never a wrapped
// small positive start that serves a real page.
func TestPageBoundsOverflow(t *testing.T) {
	if start, end := pageBounds(1<<62, 200, 50); start != 50 || end != 50 {
		t.Fatalf("huge page = (%d,%d), want (50,50)", start, end)
	}
	if start, end := pageBounds(3, 20, 50); start != 40 || end != 50 {
		t.Fatalf("page 3 = (%d,%d), want (40,50)", start, end)
	}
	if start, end := pageBounds(1, 20, 0); start != 0 || end != 0 {
		t.Fatalf("empty total = (%d,%d), want (0,0)", start, end)
	}
	if start, end := pageBounds(2, 20, 20); start != 20 || end != 20 {
		t.Fatalf("past-end page = (%d,%d), want (20,20)", start, end)
	}
}

// Verify 7-2: the jitter average divides by valid samples only; the -1
// sentinel neither dilutes the mean nor fabricates a 0 for unmeasured groups.
func TestPathQualityJitterAverageUsesValidSamples(t *testing.T) {
	groups := aggregatePathQuality([]pathQualityObservation{
		{PathKey: "p", JitterMs: -1, AvgLatencyMs: 10},
		{PathKey: "p", JitterMs: 20, AvgLatencyMs: 10},
		{PathKey: "q", JitterMs: -1, AvgLatencyMs: 10},
	})
	byKey := make(map[string]pathQualityItem, len(groups))
	for _, g := range groups {
		byKey[g.PathKey] = g
	}
	if got := byKey["p"].AvgJitterMs; got == nil || *got != 20 {
		t.Fatalf("mixed samples avg jitter = %v, want 20", got)
	}
	if got := byKey["q"].AvgJitterMs; got != nil {
		t.Fatalf("all-sentinel avg jitter = %v, want nil", *got)
	}
}
