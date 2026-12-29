package handler

import (
	"context"
	"fmt"
	"testing"
)

// validateNumericConfigs guards the two silent failure modes: a negative
// window pushes the cleanup cutoff into the future (deleting every row) and a
// zero interval panics time.NewTicker in a goroutine with no recover.
func TestValidateNumericConfigs(t *testing.T) {
	cases := []struct {
		name    string
		key     string
		val     string
		wantErr bool
	}{
		{"zero interval rejected", "cleanup_interval_minutes", "0", true},
		{"negative interval rejected", "cleanup_interval_minutes", "-5", true},
		{"non-numeric rejected", "cleanup_interval_minutes", "abc", true},
		{"positive interval ok", "cleanup_interval_minutes", "30", false},
		{"whitespace tolerated", "cleanup_interval_minutes", " 45 ", false},
		{"negative window rejected", "fetch_history_window_days", "-1", true},
		{"zero window allowed (disables)", "node_never_alive_retention_days", "0", false},
		{"negative hours rejected", "node_exhausted_archive_hours", "-2", true},
		{"untracked key untouched", "dist_max_nodes", "-1", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateNumericConfigs(map[string]string{c.key: c.val})
			if c.wantErr && err == nil {
				t.Fatalf("%s=%q must be rejected, got nil", c.key, c.val)
			}
			if !c.wantErr && err != nil {
				t.Fatalf("%s=%q must be accepted, got %v", c.key, c.val, err)
			}
		})
	}
}

func TestValidateUnmeasuredScoreCap(t *testing.T) {
	cases := []struct {
		name    string
		cap     string
		grade   string
		wantErr bool
	}{
		{name: "disabled", cap: "0", grade: "0.85"},
		{name: "disabled with invalid grade", cap: "0", grade: "NaN", wantErr: true},
		{name: "valid", cap: "0.84", grade: "0.85"},
		{name: "negative", cap: "-0.1", grade: "0.85", wantErr: true},
		{name: "above one", cap: "1.1", grade: "0.85", wantErr: true},
		{name: "nan", cap: "NaN", grade: "0.85", wantErr: true},
		{name: "infinity", cap: "+Inf", grade: "0.85", wantErr: true},
		{name: "reaches s threshold", cap: "0.85", grade: "0.85", wantErr: true},
		{name: "grade below cap", cap: "0.84", grade: "0.80", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateUnmeasuredScoreCap(tc.cap, tc.grade)
			if tc.wantErr && err == nil {
				t.Fatalf("cap=%q grade=%q must be rejected", tc.cap, tc.grade)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("cap=%q grade=%q must be accepted: %v", tc.cap, tc.grade, err)
			}
		})
	}
}

func TestValidateScoringCrossFields(t *testing.T) {
	if err := validateScoringCrossFields(map[string]string{"score_speed_mult_min": "1.2", "score_speed_mult_max": "1.1"}); err == nil {
		t.Fatal("inverted speed multiplier range must be rejected")
	}
	if err := validateScoringCrossFields(map[string]string{"grade_s_min": "0.7", "grade_a_min": "0.8", "grade_b_min": "0.6", "grade_c_min": "0.3"}); err == nil {
		t.Fatal("non-descending grade thresholds must be rejected")
	}
	if err := validateScoringCrossFields(map[string]string{"score_weight_latency": "0", "score_weight_stability": "0"}); err == nil {
		t.Fatal("zero quality weights must be rejected")
	}
}

func TestValidateScoringConfigIgnoresUnrelatedChanges(t *testing.T) {
	if err := validateScoringConfig(nil, map[string]string{"dist_max_nodes": "100"}); err != nil {
		t.Fatalf("unrelated config change must not require scoring rows: %v", err)
	}
}

func TestChangedConfigKeysOnlyIncludesActualChanges(t *testing.T) {
	previous := map[string]string{"score_unmeasured_max": "0.84", "node_max_stale_hours": "12"}
	incoming := map[string]string{"score_unmeasured_max": "0.84", "node_max_stale_hours": "24", "dist_max_nodes": "200"}
	got := changedConfigKeys(previous, incoming)
	if _, ok := got["score_unmeasured_max"]; ok {
		t.Fatal("unchanged scoring value must not trigger refresh")
	}
	if _, ok := got["node_max_stale_hours"]; !ok {
		t.Fatal("changed cache value must trigger refresh")
	}
	if _, ok := got["dist_max_nodes"]; !ok {
		t.Fatal("new config key must be reported as changed")
	}
}

func TestConfigRefreshKeyAllowLists(t *testing.T) {
	if !hasConfigKey(map[string]struct{}{"grade_s_min": {}}, scoringValidationKeys) {
		t.Fatal("grade threshold must trigger scoring refresh")
	}
	if hasConfigKey(map[string]struct{}{"dist_max_nodes": {}}, scoringValidationKeys) {
		t.Fatal("distribution count must not trigger scoring refresh")
	}
	if !hasConfigKey(map[string]struct{}{"node_distribute_filter": {}}, cacheRefreshKeys) {
		t.Fatal("distribution filter must trigger cache refresh")
	}
	if hasConfigKey(map[string]struct{}{"filename_clash": {}}, cacheRefreshKeys) {
		t.Fatal("filename changes must not trigger cache refresh")
	}
}

func TestRefreshRuntimeConfigOrdersScoringBeforeCache(t *testing.T) {
	events := make(chan string, 2)
	refreshRuntimeConfig(context.Background(), map[string]struct{}{"grade_s_min": {}, "node_max_stale_hours": {}}, fakeScoreRefresh{events: events}, fakeCacheRefresh{events: events})
	if got := <-events; got != "score" {
		t.Fatalf("first event = %q, want score", got)
	}
	if got := <-events; got != "cache" {
		t.Fatalf("second event = %q, want cache", got)
	}
}

func TestRefreshRuntimeConfigKeepsCacheAfterScoreFailure(t *testing.T) {
	// Audit 6-14: cache keys in the same batch are independent of the
	// scoring outcome; their rebuild must survive a scoring failure.
	events := make(chan string, 2)
	refreshRuntimeConfig(context.Background(), map[string]struct{}{"grade_s_min": {}, "node_max_stale_hours": {}}, fakeScoreRefresh{events: events, fail: true}, fakeCacheRefresh{events: events})
	if got := <-events; got != "score" {
		t.Fatalf("first event = %q, want score", got)
	}
	if got := <-events; got != "cache" {
		t.Fatalf("second event = %q, want cache", got)
	}
}

func TestRefreshRuntimeConfigScoringOnlyFailureSkipsCache(t *testing.T) {
	events := make(chan string, 2)
	refreshRuntimeConfig(context.Background(), map[string]struct{}{"grade_s_min": {}}, fakeScoreRefresh{events: events, fail: true}, fakeCacheRefresh{events: events})
	if got := <-events; got != "score" {
		t.Fatalf("first event = %q, want score", got)
	}
	select {
	case got := <-events:
		t.Fatalf("unexpected event for scoring-only batch: %q", got)
	default:
	}
}

func TestRefreshRuntimeConfigCacheOnly(t *testing.T) {
	events := make(chan string, 1)
	refreshRuntimeConfig(context.Background(), map[string]struct{}{"node_max_stale_hours": {}}, nil, fakeCacheRefresh{events: events})
	if got := <-events; got != "cache" {
		t.Fatalf("event = %q, want cache", got)
	}
}

type fakeScoreRefresh struct {
	events chan<- string
	fail   bool
}

func (f fakeScoreRefresh) RefreshAfterConfigChange(context.Context, map[string]struct{}) (int, error) {
	f.events <- "score"
	if f.fail {
		return 0, fmt.Errorf("forced scoring failure")
	}
	return 1, nil
}

type fakeCacheRefresh struct{ events chan<- string }

func (f fakeCacheRefresh) TriggerRebuild(context.Context) { f.events <- "cache" }

// Audit 5-5: a syntactically broken distribute filter is rejected at
// save time instead of silently disabling filtering at rebuild.
func TestValidateDistributeFilter(t *testing.T) {
	if err := validateDistributeFilter(map[string]string{"node_distribute_filter": "Score > 0.5"}); err != nil {
		t.Fatalf("valid expression rejected: %v", err)
	}
	if err := validateDistributeFilter(map[string]string{"node_distribute_filter": "Score >>"}); err == nil {
		t.Fatal("broken expression accepted")
	}
	if err := validateDistributeFilter(map[string]string{"node_distribute_filter": "Nope > 1"}); err == nil {
		t.Fatal("expression with unknown field accepted")
	}
	if err := validateDistributeFilter(map[string]string{"other": "x"}); err != nil {
		t.Fatalf("unrelated key rejected: %v", err)
	}
	if err := validateDistributeFilter(map[string]string{"node_distribute_filter": ""}); err != nil {
		t.Fatalf("empty filter rejected: %v", err)
	}
}

func TestValidateDistConfigs(t *testing.T) {
	cases := []struct {
		name    string
		in      map[string]string
		wantErr bool
	}{
		{"negative interval", map[string]string{"dist_profile_update_interval": "-1"}, true},
		{"interval ok", map[string]string{"dist_profile_update_interval": "24"}, false},
		{"max nodes zero is unlimited", map[string]string{"dist_max_nodes": "0"}, false},
		{"max nodes negative", map[string]string{"dist_max_nodes": "-5"}, true},
		{"score below zero", map[string]string{"dist_other_min_score": "-1"}, true},
		{"score above one", map[string]string{"dist_selfbuilt_min_score": "1.5"}, true},
		{"score ok", map[string]string{"dist_other_fallback_min": "0.35"}, false},
		{"bool true spelling", map[string]string{"dist_require_ipv4": "true"}, false},
		{"bool yes spelling", map[string]string{"dist_require_ipv4": "yes"}, false},
		{"bool off spelling", map[string]string{"dist_require_ipv4": "OFF"}, false},
		{"bool junk", map[string]string{"dist_require_ipv4": "maybe"}, true},
		{"empty int clears to default", map[string]string{"dist_max_nodes": ""}, false},
		{"empty float clears to default", map[string]string{"dist_other_min_score": "  "}, false},
		{"empty bool clears to default", map[string]string{"dist_require_ipv4": ""}, false},
		{"empty fallback clears to default", map[string]string{"dist_selfsigned_fallback": ""}, false},
		{"fallback junk", map[string]string{"dist_selfsigned_fallback": "sometimes"}, true},
		{"port junk", map[string]string{"dist_cf_port_variants": "8443,99999"}, true},
		{"region junk", map[string]string{"dist_smart_regions": "HK,HKG"}, true},
		{"untouched keys ignored", map[string]string{"cleanup_interval_minutes": "-1"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := validateDistConfigs(c.in); (err != nil) != c.wantErr {
				t.Fatalf("validateDistConfigs(%v) err=%v, wantErr=%v", c.in, err, c.wantErr)
			}
		})
	}
}
