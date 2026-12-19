package scoring

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// Audit 4-4: speed evidence expires relative to the newest latency record, so
// an ancient reading cannot pin a node forever, and a normal refresh interval
// never expires.
func TestSpeedEvidenceFresh(t *testing.T) {
	newestAt := time.Date(2026, time.December, 12, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		evidenceAt time.Time
		want       bool
	}{
		{"same timestamp", newestAt, true},
		{"normal refresh interval", newestAt.Add(-24 * time.Hour), true},
		{"exactly seven days old", newestAt.Add(-7 * 24 * time.Hour), true},
		{"older than seven days", newestAt.Add(-7*24*time.Hour - time.Nanosecond), false},
		{"ancient evidence", newestAt.Add(-30 * 24 * time.Hour), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := speedEvidenceFresh(c.evidenceAt, newestAt); got != c.want {
				t.Fatalf("speedEvidenceFresh(%s, %s) = %v, want %v", c.evidenceAt, newestAt, got, c.want)
			}
		})
	}
}

// The evidence is independent of the latency window: a sub-floor reading that
// sits outside the 20 rows still hard-zeros, and an expired reading (passed
// as 0) takes the unmeasured path even if a stale row inside the window still
// carries it.
func TestComputeScoreUsesIndependentSpeedEvidence(t *testing.T) {
	snap := *scoringSnap.Load()
	snap.SpeedAnchorKbps = 25000
	snap.SpeedNeutralKbps = 500
	snap.SpeedMultMin = 0.45
	snap.SpeedMultMax = 1.15
	snap.SpeedUnusableKbps = 400
	snap.SpeedGateKbps = 5000
	snap.SpeedGatePenalty = 0.75
	snap.UnmeasuredCap = 0.84

	records := make([]model.NodeDeepCheck, 20)
	for i := range records {
		records[i] = model.NodeDeepCheck{AvgLatencyMs: 0, JitterMs: 0}
	}
	got := computeScore(records, 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveExp, &snap, 200)
	if got != 0 {
		t.Fatalf("score = %v, want hard zero for independent low-speed evidence", got)
	}
	breakdown := ExplainScore(records, BreakdownParams{
		Alpha: 0.7, WLatency: 0.7, WStability: 0.3,
		LatencyAnchorMs: 1500, JitterAnchorMs: 400, Curve: curveExp,
	}, &snap, 200)
	if breakdown.Score != got || breakdown.SpeedKbps != 200 || breakdown.SpeedMultiplier != 0 {
		t.Fatalf("independent low-speed evidence produced %+v", breakdown)
	}

	records[0].SpeedKbps = 200 // stale row inside the window; expired evidence passes 0
	got = computeScore(records, 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveExp, &snap, 0)
	if got != snap.UnmeasuredCap {
		t.Fatalf("score = %v, want unmeasured cap %v without hard zero", got, snap.UnmeasuredCap)
	}
	breakdown = ExplainScore(records, BreakdownParams{
		Alpha: 0.7, WLatency: 0.7, WStability: 0.3,
		LatencyAnchorMs: 1500, JitterAnchorMs: 400, Curve: curveExp,
	}, &snap, 0)
	if breakdown.Score != got || breakdown.SpeedKbps != 0 || !breakdown.CapApplied {
		t.Fatalf("expired evidence did not take the unmeasured path: %+v", breakdown)
	}
}
