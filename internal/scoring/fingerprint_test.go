package scoring

import (
	"testing"
	"time"
)

// The fingerprint is how ExplainNode decides a stored score was computed under
// different settings. It must move when the jitter aggregation mode moves:
// median and mean produce different numbers from the same records, so a row
// computed under one and labelled as the other is misreported as up to date.
func TestFingerprintTracksJitterMode(t *testing.T) {
	prev := *scoringSnap.Load()
	defer scoringSnap.Store(&prev)

	p := scoreParams{alpha: 0.7}
	updateScoringSnapshot(func(s *scoringSnapshot) { s.JitterMedian = false })
	mean := paramsFingerprint(p, scoringSnap.Load())
	updateScoringSnapshot(func(s *scoringSnapshot) { s.JitterMedian = true })
	median := paramsFingerprint(p, scoringSnap.Load())

	if mean == median {
		t.Fatal("fingerprint ignores the jitter aggregation mode")
	}
}

// The history cutoff changes which records enter computeScore, so it belongs in
// the fingerprint too.
func TestFingerprintTracksHistoryCutoff(t *testing.T) {
	p := scoreParams{alpha: 0.7}
	open := paramsFingerprint(p, scoringSnap.Load())

	p.historySince = time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	cut := paramsFingerprint(p, scoringSnap.Load())

	if open == cut {
		t.Fatal("fingerprint ignores score_history_since")
	}
}

// affectsStoredScores decides whether a config change forces a rescore. A key
// in the wrong bucket either leaves the pool ranked by the old formula or makes
// every edit pay for a pointless full pass.
func TestAffectsStoredScores(t *testing.T) {
	cases := []struct {
		key  string
		want bool
	}{
		{"score_max_latency_ms", true},
		{"score_curve", true},
		{"score_history_since", true},
		{"score_decay_alpha", true},
		{"grade_c_min", true},
		{"grade_jitter_weight", true},
		// Parsed for backward compatibility but no longer read by computeScore.
		{"score_weight_speed", false},
		// Belongs to distribution/cleanup, not scoring.
		{"node_max_stale_hours", false},
	}
	for _, tc := range cases {
		if got := affectsStoredScores(map[string]struct{}{tc.key: {}}); got != tc.want {
			t.Fatalf("affectsStoredScores(%q) = %v, want %v", tc.key, got, tc.want)
		}
	}
}
