package scoring

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// A throughput reading must survive the latency-only rounds that follow it.
//
// Measurements happen once per check_speed_refresh_hours while latency is
// checked every cycle, so the newest record is almost always a latency-only row
// with SpeedKbps 0. Reading records[0] discarded the measurement on the very
// next round: on 2026-12-05, 255 of 271 nodes with a sub-400 kbps reading had 0
// in their latest row, the unusable floor never fired, and they kept shipping.
//
// Since audit 4-4 the evidence is selected by loadSpeedEvidence outside the
// latency window and passed in; speedOf stands in for that selection here.
func TestSpeedSurvivesLatencyOnlyRounds(t *testing.T) {
	recs := []model.NodeDeepCheck{
		{AvgLatencyMs: 400, JitterMs: 30, SpeedKbps: 0},   // newest: latency only
		{AvgLatencyMs: 400, JitterMs: 30, SpeedKbps: 0},   // latency only
		{AvgLatencyMs: 400, JitterMs: 30, SpeedKbps: 320}, // the measurement, 40 KB/s
	}
	got := computeScore(recs, 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveLog, scoringSnap.Load(), speedOf(recs))

	// 320 kbps is under the 400 kbps unusable floor, so the score must be 0.
	if got != 0 {
		t.Fatalf("a sub-floor reading buried under latency-only rounds scored %.3f, want 0; the measurement was dropped", got)
	}
}

// A fast reading must equally survive the latency-only rounds that follow.
func TestFastReadingSurvivesLatencyOnlyRounds(t *testing.T) {
	withSpeed := []model.NodeDeepCheck{
		{AvgLatencyMs: 400, JitterMs: 30, SpeedKbps: 0},
		{AvgLatencyMs: 400, JitterMs: 30, SpeedKbps: 16000},
	}
	withoutSpeed := []model.NodeDeepCheck{
		{AvgLatencyMs: 400, JitterMs: 30, SpeedKbps: 0},
		{AvgLatencyMs: 400, JitterMs: 30, SpeedKbps: 0},
	}
	fast := computeScore(withSpeed, 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveLog, scoringSnap.Load(), speedOf(withSpeed))
	neutral := computeScore(withoutSpeed, 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveLog, scoringSnap.Load(), speedOf(withoutSpeed))
	if fast <= neutral {
		t.Fatalf("16 MB/s scored %.3f, not above the unmeasured %.3f; the reading was dropped", fast, neutral)
	}
}
