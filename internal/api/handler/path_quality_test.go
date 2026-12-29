package handler

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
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
		"jsonb_typeof(v.verdict) IS DISTINCT FROM 'boolean'",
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
	want := "AND (NOT ? OR v.verdict IS DISTINCT FROM 'false'::jsonb)"
	if !strings.Contains(q, want) {
		t.Fatalf("coverage query missing path gate %q:\n%s", want, q)
	}
	if !strings.Contains(q, "upper(n.region) IN (?,?) OR n.score * 100 >= ?") {
		t.Fatalf("coverage query lost region/score gate:\n%s", q)
	}

	cutoff := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	for _, requirePathOK := range []bool{true, false} {
		verdictCutoff := cutoff.Add(-6 * 24 * time.Hour)
		args := pathCoverageArgs(common, 70, 70, requirePathOK, cutoff, verdictCutoff)
		if len(args) != 8 {
			t.Fatalf("args=%v, want 8 arguments", args)
		}
		if args[0] != verdictCutoff || args[1] != true || args[2] != 70 ||
			args[3] != cutoff ||
			args[4] != "HK" || args[5] != "JP" ||
			args[6] != float64(70) || args[7] != requirePathOK {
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
	args := pathCoverageArgs([]string{"JP"}, 0, 55, true, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC))
	if args[1] != false || args[2] != 0 {
		t.Fatalf("disabled unverified admission args=%v", args)
	}
	if args[len(args)-2] != float64(55) || args[len(args)-1] != true {
		t.Fatalf("score/path arguments=%v", args)
	}
}

// B2 regression: pathCoverageQuery must actually execute on SQLite. The
// outer SELECT used to reference dc.metadata, which only exists inside the
// ranked CTE, so the query died with "no such column: dc.metadata" before
// returning a row. Seeding every verdict shape and asserting the exact
// counts keeps the SQLite semantics honest: only JSON booleans count as
// verdicts, and only a measured false is excluded by the path gate.
func TestPathCoverageQueryRunsOnSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coverage.sqlite")
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.NodeDeepCheck{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	now := time.Now()
	type checkSpec struct {
		age      time.Duration
		source   string
		metadata string
	}
	type nodeSpec struct {
		region string
		score  float64
		alive  bool
		checks []checkSpec
	}
	// A passed, B failed, C no path_ok key, D JSON null, E dead (excluded by
	// alive), F failed behind the path gate, G never checked, H malformed
	// metadata, I latest direct beats an older direct and a newer proxy row,
	// J a "true" string is not a verdict.
	specs := []nodeSpec{
		{region: "HK", score: 0.90, alive: true, checks: []checkSpec{{age: -time.Hour, source: "direct", metadata: `{"path_ok":true}`}}},
		{region: "US", score: 0.20, alive: true, checks: []checkSpec{{age: -time.Hour, source: "direct", metadata: `{"path_ok":false}`}}},
		{region: "JP", score: 0.50, alive: true, checks: []checkSpec{{age: -time.Hour, source: "direct", metadata: `{"path_key":"p"}`}}},
		{region: "US", score: 0.80, alive: true, checks: []checkSpec{{age: -time.Hour, source: "direct", metadata: `{"path_ok":null}`}}},
		{region: "HK", score: 0.90, alive: false, checks: []checkSpec{{age: -time.Hour, source: "direct", metadata: `{"path_ok":true}`}}},
		{region: "HK", score: 0.10, alive: true, checks: []checkSpec{{age: -time.Hour, source: "direct", metadata: `{"path_ok":false}`}}},
		{region: "", score: 0.95, alive: true},
		{region: "HK", score: 0.60, alive: true, checks: []checkSpec{{age: -time.Hour, source: "direct", metadata: `not-json`}}},
		{region: "HK", score: 0.90, alive: true, checks: []checkSpec{
			{age: -3 * time.Hour, source: "direct", metadata: `{"path_ok":false}`},
			{age: -2 * time.Hour, source: "direct", metadata: `{"path_ok":true}`},
			{age: -time.Hour, source: "proxy", metadata: `{"path_ok":false}`},
		}},
		{region: "HK", score: 0.55, alive: true, checks: []checkSpec{{age: -time.Hour, source: "direct", metadata: `{"path_ok":"true"}`}}},
	}
	for _, s := range specs {
		id := uuid.New()
		n := model.Node{ID: id, Hash: id.String(), Server: id.String() + ".example", Protocol: "vless", Raw: "{}", Region: s.region, Score: s.score, Alive: s.alive}
		if err := db.Create(&n).Error; err != nil {
			t.Fatalf("seed node: %v", err)
		}
		for _, c := range s.checks {
			dc := model.NodeDeepCheck{NodeID: id, Source: c.source, Metadata: c.metadata, AvgLatencyMs: 100, JitterMs: 5, CheckedAt: now.Add(c.age)}
			if err := db.Create(&dc).Error; err != nil {
				t.Fatalf("seed deep check: %v", err)
			}
		}
	}

	common := []string{"HK"}
	query := pathCoverageQuery(common, "sqlite")
	args := pathCoverageArgs(common, 70, 70, true, dbtime.Value(db, now.Add(-24*time.Hour)), dbtime.Value(db, now.Add(-7*24*time.Hour)))
	var row struct {
		Alive          int64 `gorm:"column:alive"`
		Passed         int64 `gorm:"column:passed"`
		HasVerdict     int64 `gorm:"column:has_verdict"`
		Failed         int64 `gorm:"column:failed"`
		Unverified     int64 `gorm:"column:unverified"`
		UnverifiedHigh int64 `gorm:"column:unverified_high"`
		CheckedLast24h int64 `gorm:"column:checked_last_24h"`
		Distributable  int64 `gorm:"column:distributable"`
	}
	if err := db.Raw(query, args...).Scan(&row).Error; err != nil {
		t.Fatalf("pathCoverageQuery failed on sqlite: %v\n%s", err, query)
	}
	got := map[string]int64{
		"alive": row.Alive, "passed": row.Passed, "has_verdict": row.HasVerdict,
		"failed": row.Failed, "unverified": row.Unverified, "unverified_high": row.UnverifiedHigh,
		"checked_last_24h": row.CheckedLast24h, "distributable": row.Distributable,
	}
	want := map[string]int64{
		"alive": 9, "passed": 2, "has_verdict": 4, "failed": 2,
		"unverified": 5, "unverified_high": 2, "checked_last_24h": 8, "distributable": 5,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %d, want %d", k, got[k], v)
		}
	}
}
