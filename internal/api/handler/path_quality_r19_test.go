package handler

import (
	"testing"
	"time"
)

func TestAggregatePathQualityZeroLatencySample(t *testing.T) {
	observations := []pathQualityObservation{{
		PathKey:      "p",
		AvgLatencyMs: 0,
		JitterMs:     0,
		CheckedAt:    time.Unix(1, 0),
		Protocol:     "vless",
		Region:       "HK",
		RegionSource: "native_egress",
		Alive:        true,
	}}

	got := aggregatePathQuality(observations)
	if len(got) != 1 {
		t.Fatalf("aggregatePathQuality() returned %d groups, want 1", len(got))
	}
	if got[0].AvgLatencyMs == nil || *got[0].AvgLatencyMs != 0 {
		t.Errorf("AvgLatencyMs = %v, want non-nil 0", got[0].AvgLatencyMs)
	}
	if got[0].P50LatencyMs == nil || *got[0].P50LatencyMs != 0 {
		t.Errorf("P50LatencyMs = %v, want non-nil 0", got[0].P50LatencyMs)
	}
	for _, reason := range got[0].ShadowReasons {
		if reason == "no_latency_sample" {
			t.Error("ShadowReasons contains no_latency_sample")
		}
	}

	observations = append(observations, pathQualityObservation{
		PathKey:      "p",
		AvgLatencyMs: -1,
		JitterMs:     0,
		CheckedAt:    time.Unix(2, 0),
		Protocol:     "vless",
		Region:       "HK",
		RegionSource: "native_egress",
		Alive:        true,
	})
	got = aggregatePathQuality(observations)
	if len(got) != 1 {
		t.Fatalf("aggregatePathQuality() with negative latency returned %d groups, want 1", len(got))
	}
	if got[0].AvgLatencyMs == nil || *got[0].AvgLatencyMs != 0 {
		t.Errorf("AvgLatencyMs with negative sample = %v, want non-nil 0", got[0].AvgLatencyMs)
	}
}
