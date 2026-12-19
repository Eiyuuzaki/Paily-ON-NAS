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
			if got := speedEvidenceFresh(c.evidenceAt, newestAt, defaultSpeedEvidenceMaxAge); got != c.want {
				t.Fatalf("speedEvidenceFresh(%s, %s) = %v, want %v", c.evidenceAt, newestAt, got, c.want)
			}
		})
	}
}

// Cross-review M4: the evidence window derives from the configured speed
// refresh period — max(2*refresh, 7d) — so raising the period cannot
// silently expire every reading at seven days.
func TestSpeedEvidenceMaxAgeFor(t *testing.T) {
	tests := []struct {
		name         string
		refreshHours float64
		want         time.Duration
	}{
		{"zero refresh uses floor", 0, 7 * 24 * time.Hour},
		{"168 hours uses twice refresh", 168, 14 * 24 * time.Hour},
		{"720 hours uses twice refresh", 720, 60 * 24 * time.Hour},
		{"24 hours uses floor", 24, 7 * 24 * time.Hour},
		{"extremely large refresh is capped", 1e300, 10 * 365 * 24 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := speedEvidenceMaxAgeFor(tt.refreshHours)
			if got != tt.want {
				t.Fatalf("speedEvidenceMaxAgeFor(%v) = %v, want %v", tt.refreshHours, got, tt.want)
			}
			if got <= 0 {
				t.Fatalf("speedEvidenceMaxAgeFor(%v) = %v, want a positive duration", tt.refreshHours, got)
			}
		})
	}
}

func TestSpeedEvidenceFreshWithConfiguredRefreshWindow(t *testing.T) {
	now := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	evidenceAt := now.Add(-10 * 24 * time.Hour)

	if !speedEvidenceFresh(evidenceAt, now, speedEvidenceMaxAgeFor(720)) {
		t.Fatal("10-day-old evidence should be fresh with a 720-hour refresh period")
	}
	// The previous fixed 7-day window would have rejected this evidence.
	if speedEvidenceFresh(evidenceAt, now, defaultSpeedEvidenceMaxAge) {
		t.Fatal("10-day-old evidence should be stale under the previous 7-day window")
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
