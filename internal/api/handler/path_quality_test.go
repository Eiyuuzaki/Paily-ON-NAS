package handler

import (
	"strings"
	"testing"
	"time"
)

func TestAggregatePathQualityUsesTriStateCapabilities(t *testing.T) {
	rows := []pathQualityObservation{
		{PathKey: "p", AvgLatencyMs: 100, JitterMs: 10, CheckedAt: time.Unix(1, 0), StreamingResult: `{"access-chatgpt":true,"layer-egress":false}`, Protocol: "vless", Region: "HK", RegionSource: "native_egress", Alive: true},
		{PathKey: "p", AvgLatencyMs: 300, JitterMs: 30, CheckedAt: time.Unix(2, 0), FailReasonsJSON: `{"timeout":2}`, StreamingResult: `{"access-chatgpt":false}`, Protocol: "vless", Region: "US", RegionSource: "unknown", Alive: false},
	}
	got := aggregatePathQuality(rows)
	if len(got) != 1 {
		t.Fatalf("groups=%d, want 1", len(got))
	}
	p := got[0]
	if p.Nodes != 2 || p.Alive != 1 {
		t.Fatalf("nodes/alive=%d/%d", p.Nodes, p.Alive)
	}
	if c := p.Capabilities["access-chatgpt"]; c.Passed != 1 || c.Failed != 1 || c.Unknown != 0 {
		t.Fatalf("chatgpt=%+v", c)
	}
	if p.FailReasons["timeout"] != 2 {
		t.Fatalf("fail reasons=%v", p.FailReasons)
	}
	if c := p.Capabilities["access-netflix"]; c.Unknown != 2 || c.Passed != 0 || c.Failed != 0 {
		t.Fatalf("netflix=%+v", c)
	}
	if p.ObservedRuns != 0 {
		t.Fatalf("observed runs=%d", p.ObservedRuns)
	}
	if p.ShadowClass != "standby_candidate" {
		t.Fatalf("shadow class=%s", p.ShadowClass)
	}
	if p.AvgLatencyMs == nil || *p.AvgLatencyMs != 200 || p.P50LatencyMs == nil || *p.P50LatencyMs != 100 {
		t.Fatalf("latencies avg=%v p50=%v", p.AvgLatencyMs, p.P50LatencyMs)
	}
}

func TestAggregatePathQualityTreatsNullCapabilityAsUnknown(t *testing.T) {
	rows := []pathQualityObservation{{PathKey: "p", StreamingResult: "{\"access-chatgpt\":null,\"access-netflix\":false}", Protocol: "vless", RegionSource: "native_egress", Alive: true}}
	got := aggregatePathQuality(rows)
	c := got[0].Capabilities["access-chatgpt"]
	if c.Passed != 0 || c.Failed != 0 || c.Unknown != 1 {
		t.Fatalf("null capability=%+v", c)
	}
	c = got[0].Capabilities["access-netflix"]
	if c.Passed != 0 || c.Failed != 1 || c.Unknown != 0 {
		t.Fatalf("false capability=%+v", c)
	}
	if c := got[0].Capabilities["quic"]; c.Passed != 0 || c.Failed != 0 || c.Unknown != 1 {
		t.Fatalf("unprobed QUIC capability=%+v", c)
	}
}

func TestPathCoverageQuerySplitsVerdictCoverageFromPassed(t *testing.T) {
	q := pathCoverageQuery([]string{"HK", "JP"}, "postgres")
	for _, want := range []string{
		"WHERE dc.source = 'direct'",
		"ORDER BY dc.checked_at DESC, dc.id DESC",
		"AS passed",
		"AS has_verdict",
		"AS failed",
		"jsonb_typeof(l.verdict) IS DISTINCT FROM 'boolean'",
		"WHERE n.alive AND n.archived_at IS NULL",
	} {
		if !strings.Contains(q, want) {
			t.Fatalf("coverage query missing %q:\n%s", want, q)
		}
	}
	if strings.Contains(q, "AS verified") {
		t.Fatalf("verified should be a response alias for has_verdict:\n%s", q)
	}
	if strings.Contains(q, "DISTINCT ON") || strings.Contains(q, "now() - interval") {
		t.Fatalf("postgres query should use portable latest-row form:\n%s", q)
	}
	sq := pathCoverageQuery([]string{"HK", "JP"}, "sqlite")
	for _, want := range []string{"json_extract", "json_valid", "AS passed", "AS distributable"} {
		if !strings.Contains(sq, want) {
			t.Fatalf("sqlite coverage query missing %q:\n%s", want, sq)
		}
	}
	for _, banned := range []string{"jsonb", "DISTINCT ON", "::"} {
		if strings.Contains(sq, banned) {
			t.Fatalf("sqlite coverage query contains postgres-only %q:\n%s", banned, sq)
		}
	}
}

func TestPathCoverageDistributablePathGate(t *testing.T) {
	common := []string{"HK", "JP"}
	q := pathCoverageQuery(common, "postgres")
	want := "AND (NOT ? OR l.verdict IS DISTINCT FROM 'false'::jsonb)"
	if !strings.Contains(q, want) {
		t.Fatalf("coverage query missing path gate %q:\n%s", want, q)
	}
	if !strings.Contains(q, "upper(n.region) IN (?,?) OR n.score * 100 >= ?") {
		t.Fatalf("coverage query lost region/score gate:\n%s", q)
	}

	cutoff := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	for _, requirePathOK := range []bool{true, false} {
		args := pathCoverageArgs(common, 70, 70, requirePathOK, cutoff)
		if len(args) != 7 {
			t.Fatalf("args=%v, want 7 arguments", args)
		}
		if args[0] != true || args[1] != 70 ||
			args[2] != cutoff ||
			args[3] != "HK" || args[4] != "JP" ||
			args[5] != float64(70) || args[6] != requirePathOK {
			t.Fatalf("require_path_ok=%v: args=%v", requirePathOK, args)
		}

		// With a false verdict, IS DISTINCT FROM false is false. The
		// query's OR therefore admits it only when the gate is disabled.
		gate, ok := args[len(args)-1].(bool)
		if !ok {
			t.Fatalf("path gate argument is not bool: %T", args[len(args)-1])
		}
		admittedFalseVerdict := !gate
		if admittedFalseVerdict != !requirePathOK {
			t.Fatalf("require_path_ok=%v admits failed verdict=%v",
				requirePathOK, admittedFalseVerdict)
		}
	}
}

func TestPathCoverageArgsDisabledUnverifiedAdmission(t *testing.T) {
	args := pathCoverageArgs([]string{"JP"}, 0, 55, true, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
	if args[0] != false || args[1] != 0 {
		t.Fatalf("disabled unverified admission args=%v", args)
	}
	if args[len(args)-2] != float64(55) || args[len(args)-1] != true {
		t.Fatalf("score/path arguments=%v", args)
	}
}
