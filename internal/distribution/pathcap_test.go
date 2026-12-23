package distribution

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func pathEntry(t *testing.T, region, server string, port int) *cache.NodeCacheEntry {
	t.Helper()
	raw := map[string]any{
		"name":   fmt.Sprintf("host-%s-%d", server, port),
		"type":   "vmess",
		"server": server,
		"port":   port,
		"uuid":   fmt.Sprintf("00000000-0000-0000-0000-%012d", port),
		"tls":    true,
	}
	n, err := node.New(raw)
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	// Raw must carry the clash JSON: isPlaintext reads the TLS flag out of it,
	// and an empty raw reads as a plaintext node.
	b, _ := json.Marshal(n.ClashMap())
	return &cache.NodeCacheEntry{ProxyNode: n, Raw: string(b), Region: region, Server: server, Protocol: "vmess", Score: 0.5}
}

// disableScoreFloor pins the third-party score floor off for the duration of a
// test. The fixtures here score 0.5, below the shipped default of 0.70, so
// leaving the floor on would evict them and the test would measure the floor
// instead of the cap it is about.
func disableScoreFloor(t *testing.T) {
	t.Helper()
	prev := currentOtherMinScore()
	SetOtherMinScore(0)
	t.Cleanup(func() { SetOtherMinScore(prev) })
}

// disableSameServerDedup isolates the per-path cap tests: they reuse one host on
// many ports to prove pathMax bounds multiplicity, but (server, region) collapsing
// would merge those into one entry before pathMax ever sees them.
func disableSameServerDedup(t *testing.T) {
	t.Helper()
	SetSameServerDedup(false)
	t.Cleanup(func() { SetSameServerDedup(true) })
}

// One host publishes many ports. Without a per-path cap it can fill a whole
// region's quota alone, which is how the live pool shipped 208 entries over
// only 43 distinct paths (2026-11-18). Cap must keep at most `pathMax` per host.
func TestPathCapKeepsRegionDiverse(t *testing.T) {
	disableScoreFloor(t)
	disableSameServerDedup(t)
	var cands []*cache.NodeCacheEntry
	for port := 10000; port < 10010; port++ {
		cands = append(cands, pathEntry(t, "IT", "93.184.216.1", port))
		cands = append(cands, pathEntry(t, "IT", "93.184.216.2", port))
	}
	got := SelectRegionQuota(cands, currentSelection(), "all", 4, 16, 2, true, false, "short")
	if len(got) != 4 {
		t.Fatalf("want 4 entries (2 hosts x cap 2), got %d", len(got))
	}
	perHost := map[string]int{}
	for _, s := range got {
		perHost[s.Entry.Server]++
	}
	for host, n := range perHost {
		if n > 2 {
			t.Errorf("host %s contributed %d entries, cap is 2", host, n)
		}
	}
}

// pathMax <= 0 keeps the old behaviour, so the knob is safe to disable.
func TestPathCapDisabled(t *testing.T) {
	disableScoreFloor(t)
	disableSameServerDedup(t)
	var cands []*cache.NodeCacheEntry
	for port := 10000; port < 10005; port++ {
		cands = append(cands, pathEntry(t, "IT", "93.184.216.1", port))
	}
	got := SelectRegionQuota(cands, currentSelection(), "all", 4, 16, 0, true, false, "short")
	if len(got) != 5 {
		t.Fatalf("cap disabled should keep all 5 entries, got %d", len(got))
	}
}

// The floor exists because the count caps bound quantity, not quality: without
// it a region whose entire non-CF pool is weak still fills its quota. Snapshot
// 2026-11-26 had SG shipping 16/16 sub-0.85 entries (median 0.645, 373ms).
func TestOtherScoreFloorDropsWeakEntries(t *testing.T) {
	var cands []*cache.NodeCacheEntry
	for i := 0; i < 6; i++ {
		e := pathEntry(t, "SG", "93.184.216.3", 20000+i)
		e.Score = 0.40
		cands = append(cands, e)
	}
	for i := 0; i < 3; i++ {
		e := pathEntry(t, "SG", "93.184.216.4", 21000+i)
		e.Score = 0.90
		cands = append(cands, e)
	}
	SetOtherMinScore(0.70)
	t.Cleanup(func() { SetOtherMinScore(DefaultOtherMinScore) })

	got := SelectRegionQuota(cands, currentSelection(), "all", 4, 16, 0, true, false, "short")
	for _, s := range got {
		if s.Entry.Score < 0.70 {
			t.Errorf("entry with score %.2f passed a 0.70 floor", s.Entry.Score)
		}
	}
	if len(got) == 0 {
		t.Fatal("floor must not empty a region that has passing entries")
	}
}

// A region whose whole pool is below the floor must still ship its single best
// node: IT tops out at 0.588 and PL at 0.692 on the live pool, and a region
// disappearing from every subscription is a worse outcome than one weak exit.
func TestOtherScoreFloorKeepsBestWhenAllBelow(t *testing.T) {
	var cands []*cache.NodeCacheEntry
	scores := []float64{0.31, 0.58, 0.44}
	for i, sc := range scores {
		e := pathEntry(t, "IT", "93.184.216.5", 22000+i)
		e.Score = sc
		cands = append(cands, e)
	}
	SetOtherMinScore(0.70)
	t.Cleanup(func() { SetOtherMinScore(DefaultOtherMinScore) })

	got := SelectRegionQuota(cands, currentSelection(), "all", 4, 16, 0, true, false, "short")
	if len(got) != 1 {
		t.Fatalf("want exactly 1 fallback entry, got %d", len(got))
	}
	if got[0].Entry.Score != 0.58 {
		t.Errorf("fallback must keep the best-scoring entry (0.58), got %.2f", got[0].Entry.Score)
	}
}

// CF entries are exempt: they share one Worker, so when it degrades every CF
// score falls together and a shared floor would evict the whole CF half.
func TestOtherScoreFloorLeavesCFAlone(t *testing.T) {
	var cands []*cache.NodeCacheEntry
	for i := 0; i < 3; i++ {
		raw := map[string]any{
			"name":       fmt.Sprintf("CF-HK-%02d", i),
			"type":       "vmess",
			"server":     "93.184.216.6",
			"port":       24000 + i,
			"uuid":       fmt.Sprintf("00000000-0000-0000-0000-%012d", 24000+i),
			"servername": "example.test",
			"tls":        true,
		}
		n, err := node.New(raw)
		if err != nil {
			t.Fatalf("node.New: %v", err)
		}
		// The cache rebuild's WorkerEntry flag is the identity criterion (a CF-
		// name prefix is display text and no longer classifies a node).
		b, _ := json.Marshal(n.ClashMap())
		cands = append(cands, &cache.NodeCacheEntry{
			ProxyNode: n, Raw: string(b), Region: "HK", Server: "93.184.216.6",
			Protocol: "vmess", Score: 0.20, WorkerEntry: true,
		})
	}
	SetOtherMinScore(0.70)
	t.Cleanup(func() { SetOtherMinScore(DefaultOtherMinScore) })

	got := SelectRegionQuota(cands, currentSelection(), "all", 4, 16, 0, true, false, "short")
	if len(got) != 3 {
		t.Fatalf("CF entries must bypass the third-party floor, got %d of 3", len(got))
	}
}

// The keep-one fallback has its own floor. A region whose best entry is ~0 is
// not worth advertising: EE sat at 0.061 and PL at 0.114 on 2026-11-26, and a
// client can only ever fail against those. Such a region must drop out whole.
func TestOtherFallbackDropsHopelessRegion(t *testing.T) {
	SetOtherMinScore(0.70)
	SetOtherFallbackMin(0.35)
	t.Cleanup(func() {
		SetOtherMinScore(DefaultOtherMinScore)
		SetOtherFallbackMin(DefaultOtherFallbackMin)
	})
	e := pathEntry(t, "EE", "93.184.216.7", 30000)
	e.Score = 0.061
	got := SelectRegionQuota([]*cache.NodeCacheEntry{e}, currentSelection(), "all", 4, 16, 0, true, false, "short")
	if len(got) != 0 {
		t.Fatalf("region whose best entry is 0.061 must not ship, got %d", len(got))
	}
}

// Just above the fallback bar the region keeps its single best entry.
func TestOtherFallbackKeepsRegionAboveBar(t *testing.T) {
	SetOtherMinScore(0.70)
	SetOtherFallbackMin(0.35)
	t.Cleanup(func() {
		SetOtherMinScore(DefaultOtherMinScore)
		SetOtherFallbackMin(DefaultOtherFallbackMin)
	})
	e := pathEntry(t, "DE", "93.184.216.8", 31000)
	e.Score = 0.42
	got := SelectRegionQuota([]*cache.NodeCacheEntry{e}, currentSelection(), "all", 4, 16, 0, true, false, "short")
	if len(got) != 1 {
		t.Fatalf("region above the fallback bar should keep 1 entry, got %d", len(got))
	}
}

// An airport that publishes the same machine on 443 and a spare 8443 is one
// exit, not two: the twin costs a client url-test probe and shows the subscriber
// a duplicate region. 443 must be the survivor because it is the port every
// client dials by default.
func TestDedupeSameServerPrefers443(t *testing.T) {
	disableScoreFloor(t)
	mk := func(port int, ms int) *cache.NodeCacheEntry {
		e := pathEntry(t, "VN", "93.184.216.9", port)
		e.EffLatencyMs = ms
		return e
	}
	fast8443 := mk(8443, 100)
	slow443 := mk(443, 200)

	got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{fast8443, slow443})
	if len(got) != 1 {
		t.Fatalf("want 1 survivor, got %d", len(got))
	}
	if p, _ := entryPort(got[0]); p != 443 {
		t.Errorf("443 must survive even when the spare port is faster, got %d", p)
	}
}

// A multi-egress relay exposes several ports that land in different countries.
// Those are four real exits and collapsing them would throw away coverage.
func TestDedupeSameServerKeepsDistinctRegions(t *testing.T) {
	disableScoreFloor(t)
	var cands []*cache.NodeCacheEntry
	for i, region := range []string{"SG", "JP", "US", "HK"} {
		e := pathEntry(t, region, "relay.example.invalid", 54258+i)
		cands = append(cands, e)
	}
	got := dedupeSameServer(currentSelection(), cands)
	if len(got) != 4 {
		t.Fatalf("four regions on one host must all survive, got %d", len(got))
	}
}

// With no 443 in the group the faster dial wins.
func TestDedupeSameServerFallsBackToLatency(t *testing.T) {
	disableScoreFloor(t)
	slow := pathEntry(t, "RU", "93.184.216.10", 8443)
	slow.EffLatencyMs = 350
	fast := pathEntry(t, "RU", "93.184.216.10", 9001)
	fast.EffLatencyMs = 120

	got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{slow, fast})
	if len(got) != 1 {
		t.Fatalf("want 1 survivor, got %d", len(got))
	}
	if p, _ := entryPort(got[0]); p != 9001 {
		t.Errorf("lower-latency port should win when neither is 443, got %d", p)
	}
}

// bucketEntry builds one entry for the region-quota bucket tests. Raw must carry
// the clash JSON because isCFNode and isSkipCert both read from it; a CF name
// routes the entry to the CF bucket, skip-cert-verify to the self-signed one,
// anything else to the secure bucket.
func bucketEntry(t *testing.T, name, server string, skipCert bool, score float64) *cache.NodeCacheEntry {
	t.Helper()
	raw := map[string]any{
		"name": name, "type": "vmess", "server": server, "port": 443,
		"uuid": "00000000-0000-0000-0000-000000000001", "tls": true,
	}
	if skipCert {
		raw["skip-cert-verify"] = true
	}
	n, err := node.New(raw)
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	b, _ := json.Marshal(n.ClashMap())
	return &cache.NodeCacheEntry{ProxyNode: n, Raw: string(b), Region: "HK", Server: server, Protocol: "vmess", Score: score,
		WorkerEntry: strings.HasPrefix(name, "CF-")}
}

// A region whose only survivor is CF must not be padded with sub-floor
// self-signed nodes. The gate was scoped to the secure bucket alone, so a
// region with healthy CF entries and no secure ones still shipped weak
// skip-cert exits (2026-12-02).
func TestSelfSignedTopupBlockedWhenCFSurvives(t *testing.T) {
	SetOtherMinScore(0.70)
	SetOtherFallbackMin(0.35)
	t.Cleanup(func() {
		SetOtherMinScore(DefaultOtherMinScore)
		SetOtherFallbackMin(DefaultOtherFallbackMin)
	})
	cands := []*cache.NodeCacheEntry{
		bucketEntry(t, "CF-HK-01", "93.184.216.11", false, 0.90),
		bucketEntry(t, "secure-HK", "93.184.216.12", false, 0.50),
		bucketEntry(t, "skip-HK", "93.184.216.13", true, 0.50),
	}
	got := SelectRegionQuota(cands, currentSelection(), "all", 4, 16, 0, true, false, "short")
	var shipped []string
	for _, s := range got {
		shipped = append(shipped, s.Entry.Server)
	}
	if len(shipped) != 1 || shipped[0] != "93.184.216.11" {
		t.Fatalf("only the CF survivor may ship when secure and self-signed are sub-floor, got %v", shipped)
	}
}

// Under dist_selfsigned_fallback=none the self-signed bucket never ships, so it
// cannot count as the region's survivor. Counting it stripped the secure bucket
// of its keep-one fallback and emptied regions that had a usable secure exit.
func TestNoneFallbackKeepsSecureKeepOne(t *testing.T) {
	SetOtherMinScore(0.70)
	SetOtherFallbackMin(0.35)
	t.Cleanup(func() {
		SetOtherMinScore(DefaultOtherMinScore)
		SetOtherFallbackMin(DefaultOtherFallbackMin)
	})
	cands := []*cache.NodeCacheEntry{
		bucketEntry(t, "secure-HK", "93.184.216.14", false, 0.50), // above fallback bar, below floor
		bucketEntry(t, "skip-HK", "93.184.216.15", true, 0.90),    // would ship, but fallback is none
	}
	got := SelectRegionQuota(cands, currentSelection(), "all", 4, 16, 0, true, false, "none")
	if len(got) != 1 || got[0].Entry.Server != "93.184.216.14" {
		t.Fatalf("none mode must keep the secure fallback entry and drop self-signed, got %d entries", len(got))
	}
}

// Source priority outranks the port. A paid source's spare 8443 is a better
// exit than a free source's 443 on the same host; the dedupe exists to drop a
// host's duplicate dial, not to trade the subscriber down. Before 2026-12-02
// 443 won unconditionally and a priority-2 / 0.95 entry lost to priority-0 / 0.75.
func TestDedupeSameServerSourcePriorityBeats443(t *testing.T) {
	paid8443 := pathEntry(t, "VN", "93.184.216.9", 8443)
	paid8443.SourcePriority = 2
	paid8443.Score = 0.95
	free443 := pathEntry(t, "VN", "93.184.216.9", 443)
	free443.SourcePriority = 0
	free443.Score = 0.75
	got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{free443, paid8443})
	if len(got) != 1 || got[0].SourcePriority != 2 {
		t.Fatalf("the paid entry must survive regardless of port, got %+v", got)
	}
}

// TestRankPickBreaksScoreTieOnSpeed guards the 2026-12-13 finding: score
// clamps at 1.0, so the top group hides throughput differences. The old
// tiebreak compared latency first, which kept a much faster node behind a
// lower-latency one. Throughput now goes first, latency remains second, and
// neither may be replaced by address arithmetic.
func TestRankPickBreaksScoreTieOnSpeed(t *testing.T) {
	fast := pathEntry(t, "KR", "93.184.216.16", 443)
	fast.Score, fast.EffLatencyMs, fast.SpeedKbps = 1.0, 90, 250000

	slowLatency := pathEntry(t, "KR", "93.184.216.17", 443)
	slowLatency.Score, slowLatency.EffLatencyMs, slowLatency.SpeedKbps = 1.0, 71, 8000

	xs := []*cache.NodeCacheEntry{slowLatency, fast}
	rankPick(xs)
	if xs[0].Server != "93.184.216.16" {
		t.Fatalf("tie must break on throughput before latency, got first=%s", xs[0].Server)
	}
}

// TestRankPickTieUsesSpeedWhenLatencyEqual: equal latency, higher throughput wins.
func TestRankPickTieUsesSpeedWhenLatencyEqual(t *testing.T) {
	slowNet := pathEntry(t, "KR", "93.184.216.18", 443)
	slowNet.Score, slowNet.EffLatencyMs, slowNet.SpeedKbps = 1.0, 90, 8000

	fastNet := pathEntry(t, "KR", "93.184.216.19", 443)
	fastNet.Score, fastNet.EffLatencyMs, fastNet.SpeedKbps = 1.0, 90, 25000

	xs := []*cache.NodeCacheEntry{slowNet, fastNet}
	rankPick(xs)
	if xs[0].Server != "93.184.216.19" {
		t.Fatalf("equal latency must rank by throughput, got first=%s", xs[0].Server)
	}
}

// TestRankPickTieUsesLatencyWhenSpeedEqual: latency remains the second
// tiebreak. Speed first must not turn an equal-throughput pair into an
// unordered set.
func TestRankPickTieUsesLatencyWhenSpeedEqual(t *testing.T) {
	slower := pathEntry(t, "KR", "93.184.216.18", 443)
	slower.Score, slower.EffLatencyMs, slower.SpeedKbps = 1.0, 180, 250000

	faster := pathEntry(t, "KR", "93.184.216.19", 443)
	faster.Score, faster.EffLatencyMs, faster.SpeedKbps = 1.0, 70, 250000

	xs := []*cache.NodeCacheEntry{slower, faster}
	rankPick(xs)
	if xs[0].Server != "93.184.216.19" {
		t.Fatalf("equal throughput must rank by latency, got first=%s", xs[0].Server)
	}
}

// TestRankPickScoreStillDominates: the tiebreak must not override a score
// difference, even when the worse-scoring node has the better raw metrics.
func TestRankPickScoreStillDominates(t *testing.T) {
	better := pathEntry(t, "KR", "93.184.216.19", 443)
	better.Score, better.EffLatencyMs = 0.95, 500

	worse := pathEntry(t, "KR", "93.184.216.18", 443)
	worse.Score, worse.EffLatencyMs = 0.80, 50

	xs := []*cache.NodeCacheEntry{worse, better}
	rankPick(xs)
	if xs[0].Server != "93.184.216.19" {
		t.Fatalf("score must dominate the tiebreak, got first=%s", xs[0].Server)
	}
}

// TestRankDisplaySharesTiebreak: rankDisplay is the other sort and must use
// the same speed-first tiebreak as distribution.
func TestRankDisplaySharesTiebreak(t *testing.T) {
	fast := pathEntry(t, "KR", "93.184.216.16", 443)
	fast.Score, fast.EffLatencyMs, fast.SpeedKbps = 1.0, 90, 250000

	slowLatency := pathEntry(t, "KR", "93.184.216.17", 443)
	slowLatency.Score, slowLatency.EffLatencyMs, slowLatency.SpeedKbps = 1.0, 71, 8000

	xs := []*cache.NodeCacheEntry{slowLatency, fast}
	rankDisplay(xs)
	if xs[0].Server != "93.184.216.16" {
		t.Fatalf("rankDisplay must use the same tiebreak, got first=%s", xs[0].Server)
	}
}

// Preset "other" must exclude the common regions from selection, not just
// rename them (audit 3-1).
func TestPresetOtherExcludesCommonRegions(t *testing.T) {
	disableScoreFloor(t)
	hk := pathEntry(t, "HK", "93.184.216.20", 443)
	de := pathEntry(t, "DE", "93.184.216.21", 443)

	got := SelectRegionQuota(
		[]*cache.NodeCacheEntry{hk, de},
		currentSelection(), "other", 4, 16, 0, true, false, "short",
	)
	if len(got) != 1 || got[0].Entry.Region != "DE" {
		t.Fatalf("other preset must keep only DE, got %v", got)
	}
}

// Preset "common" puts common-region blocks first so the total cap keeps
// them, even when another region's aggregate score is higher (audit 3-1).
func TestPresetCommonSortsCommonRegionsFirst(t *testing.T) {
	disableScoreFloor(t)
	hk := pathEntry(t, "HK", "93.184.216.22", 443)
	hk.Score = 0.50
	de := pathEntry(t, "DE", "93.184.216.23", 443)
	de.Score = 0.95

	got := SelectRegionQuota(
		[]*cache.NodeCacheEntry{de, hk},
		currentSelection(), "common", 4, 16, 0, true, false, "short",
	)
	if len(got) < 2 {
		t.Fatalf("want both regions, got %d entries", len(got))
	}
	if got[0].Entry.Region != "HK" {
		t.Fatalf("common region must precede DE despite its lower score, got %s", got[0].Entry.Region)
	}
}
