package cache

import (
	"strings"
	"testing"
	"time"
)

func TestRebuildDeepSQLIncludesSpeedCheckedAt(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			query := rebuildDeepSQL(dialect)
			start := strings.Index(query, "), latest_speed AS (")
			end := strings.Index(query, "\nSELECT l.node_id")
			if start < 0 || end <= start {
				t.Fatal("missing latest_speed query")
			}
			if !strings.Contains(query[start:end],
				"node_id, checker_tag, speed_kbps, checked_at") {
				t.Fatal("speed lookup must select its own checked_at")
			}
			if !strings.Contains(query, "s.checked_at AS speed_checked_at") {
				t.Fatal("result must expose the speed reading timestamp")
			}
			if !strings.Contains(query, "p.checked_at AS path_checked_at") {
				t.Fatal("result must expose the path verdict timestamp")
			}
		})
	}
}

func TestGlobalSpeedUsesReadingTime(t *testing.T) {
	at := func(hour int) time.Time {
		return time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC)
	}
	a := &NodeCacheEntry{
		SpeedKbps:         800,
		SpeedCheckedAt:    at(9),
		EvidenceCheckedAt: at(12),
		PathChecked:       true,
		PathCheckedAt:     at(9),
		PathVerified:      true,
		StreamingResult:   map[string]bool{"service": true},
	}
	b := &NodeCacheEntry{
		SpeedKbps:         300,
		SpeedCheckedAt:    at(11),
		EvidenceCheckedAt: at(11).Add(30 * time.Minute),
	}
	for _, tc := range []struct {
		name    string
		entries []*NodeCacheEntry
	}{
		{"A then B", []*NodeCacheEntry{a, b}},
		{"B then A", []*NodeCacheEntry{b, a}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sources globalEntrySources
			for _, entry := range tc.entries {
				sources.consider(entry)
			}
			got := sources.entry(nil)
			if got.SpeedKbps != 300 || !got.SpeedCheckedAt.Equal(at(11)) {
				t.Fatalf("got speed %d at %v, want 300 at %v",
					got.SpeedKbps, got.SpeedCheckedAt, at(11))
			}
			if !got.EvidenceCheckedAt.Equal(at(12)) {
				t.Fatal("ordinary deep evidence timestamp changed")
			}
			if !got.PathChecked || !got.PathVerified || !got.StreamingResult["service"] {
				t.Fatal("other deep evidence changed")
			}
			if a.SpeedKbps != 800 || !a.SpeedCheckedAt.Equal(at(9)) {
				t.Fatal("per-tag entry was mutated")
			}
		})
	}
}

func TestGlobalSpeedEqualTimesKeepFirstAndIgnoreZeroSpeed(t *testing.T) {
	at := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	first := &NodeCacheEntry{
		SpeedKbps: 800, SpeedCheckedAt: at, EvidenceCheckedAt: at,
	}
	second := &NodeCacheEntry{
		SpeedKbps: 300, SpeedCheckedAt: at, EvidenceCheckedAt: at.Add(time.Hour),
	}
	empty := &NodeCacheEntry{
		SpeedCheckedAt: at.Add(2 * time.Hour),
	}
	var sources globalEntrySources
	sources.consider(first)
	sources.consider(second)
	sources.consider(empty)
	got := sources.entry(nil)
	if got.SpeedKbps != 800 || !got.SpeedCheckedAt.Equal(at) {
		t.Fatalf("got speed %d at %v, want first reading", got.SpeedKbps, got.SpeedCheckedAt)
	}
	var missing globalEntrySources
	missing.consider(empty)
	got = missing.entry(nil)
	if got.SpeedKbps != 0 || !got.SpeedCheckedAt.IsZero() {
		t.Fatal("missing speed must have a zero timestamp")
	}
}
