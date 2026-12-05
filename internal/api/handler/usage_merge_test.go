package handler

import "testing"

// A Pages-only deployment reports every request through the Pages dataset while
// the Workers dataset stays empty.
//
// Reading only workersInvocationsAdaptive under-reported the fleet: measured
// 2026-12-05, an account serving a subscription through Pages showed 0 of its
// 100k daily requests, which made the quota gate think it was idle.
func TestMergeHourlyRequestsCountsBothDatasets(t *testing.T) {
	workers := []usageHour{
		{Hour: "2026-12-05T00:00:00Z", Requests: 100},
		{Hour: "2026-12-05T01:00:00Z", Requests: 50},
	}
	pages := []usageHour{
		{Hour: "2026-12-05T01:00:00Z", Requests: 25},
		{Hour: "2026-12-05T02:00:00Z", Requests: 75},
	}
	got := mergeHourlyRequests(workers, pages)

	want := map[string]int64{
		"2026-12-05T00:00:00Z": 100,
		"2026-12-05T01:00:00Z": 75, // 50 workers + 25 pages
		"2026-12-05T02:00:00Z": 75,
	}
	if len(got) != len(want) {
		t.Fatalf("hour buckets = %d, want %d (%v)", len(got), len(want), got)
	}
	for h, w := range want {
		if got[h] != w {
			t.Errorf("hour %s = %d, want %d", h, got[h], w)
		}
	}
}

// A Pages-only account must not read as zero: that is the exact shape that hid
// the fleet's real usage.
func TestMergeHourlyRequestsPagesOnlyIsNotZero(t *testing.T) {
	got := mergeHourlyRequests(nil, []usageHour{
		{Hour: "2026-12-05T10:00:00Z", Requests: 1234},
	})
	var total int64
	for _, v := range got {
		total += v
	}
	if total != 1234 {
		t.Fatalf("pages-only total = %d, want 1234", total)
	}
}

func TestMergeHourlyRequestsEmptyIsEmpty(t *testing.T) {
	got := mergeHourlyRequests(nil, nil)
	if len(got) != 0 {
		t.Fatalf("empty input produced %d buckets, want 0", len(got))
	}
}
