package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	nodePkg "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// mkEntry builds a cache entry whose clash map carries the given fields.
func mkEntry(t *testing.T, server, region string, fields map[string]any) *cache.NodeCacheEntry {
	t.Helper()
	raw := map[string]any{"type": "vless", "server": server}
	for k, v := range fields {
		raw[k] = v
	}
	pn, err := nodePkg.New(raw)
	if err != nil {
		t.Fatalf("build proxy node: %v", err)
	}
	return &cache.NodeCacheEntry{Server: server, Region: region, ProxyNode: pn}
}

// An IP node that presents a Worker SNI is keyed by that SNI *and* its measured
// region, not by the entry IP.
//
// Grouping by entry IP treated 321 copies of one backend as independent
// evidence. Folding the region out again made every region compete for one
// quota, which evicted 42 ms HK exits in favour of US nodes with inflated
// scores (2026-11-15: zero self-built HK in the HK group).
func TestEgressIdentityGroupsWorkerEntriesBySNIAndRegion(t *testing.T) {
	hk := mkEntry(t, "104.18.1.1", "HK", map[string]any{"servername": "w.example"})
	hkOtherIP := mkEntry(t, "104.18.2.2", "HK", map[string]any{"servername": "w.example"})
	us := mkEntry(t, "104.18.3.3", "US", map[string]any{"servername": "w.example"})

	if a, b := egressIdentity(hk), egressIdentity(hkOtherIP); a != b {
		t.Fatalf("same Worker + same region must share an identity: %q vs %q", a, b)
	}
	if a, b := egressIdentity(hk), egressIdentity(us); a == b {
		t.Fatalf("same Worker but different regions must not share an identity: %q", a)
	}
}

// A domain server is its own identity: the SNI belongs to that service.
func TestEgressIdentityUsesServerWhenNotAnIP(t *testing.T) {
	host := mkEntry(t, "relay.example.com", "HK", map[string]any{"servername": "decoy.example"})
	got := egressIdentity(host)
	if got != "srv:relay.example.com" {
		t.Fatalf("egressIdentity = %q, want srv:relay.example.com", got)
	}
}

// A node with no SNI is keyed by its server even when that server is an IP.
func TestEgressIdentityFallsBackToServerWithoutSNI(t *testing.T) {
	plain := mkEntry(t, "93.184.218.9", "HK", nil)
	got := egressIdentity(plain)
	if got != "srv:93.184.218.9" {
		t.Fatalf("egressIdentity = %q, want srv:93.184.218.9", got)
	}
}

// capByEgress keeps at most the configured number of nodes per egress, and keeps
// the highest-scoring ones rather than whichever came last.
func TestCapByEgressKeepsBestPerEgress(t *testing.T) {
	SetPerEgressCap(2)
	t.Cleanup(func() { SetPerEgressCap(DefaultPerEgressMax) })

	mk := func(server string, score float64) *cache.NodeCacheEntry {
		e := mkEntry(t, server, "HK", nil)
		e.Score = score
		return e
	}
	entries := []*cache.NodeCacheEntry{
		mk("93.184.218.1", 0.2),
		mk("93.184.218.1", 0.9),
		mk("93.184.218.1", 0.5),
		mk("93.184.218.2", 0.7),
	}
	got := capByEgress(entries, currentSelection())
	if len(got) != 3 {
		t.Fatalf("capByEgress kept %d nodes, want 3 (2 from .1 + 1 from .2)", len(got))
	}
	kept := map[float64]bool{}
	for _, e := range got {
		kept[e.Score] = true
	}
	if !kept[0.9] || !kept[0.5] {
		t.Fatalf("expected the two best of .1 (0.9, 0.5) to survive, got %v", kept)
	}
	if kept[0.2] {
		t.Fatal("the weakest entry should have been dropped")
	}
}

// A zero cap disables the limit entirely.
func TestCapByEgressZeroDisablesLimit(t *testing.T) {
	SetPerEgressCap(0)
	t.Cleanup(func() { SetPerEgressCap(DefaultPerEgressMax) })

	entries := []*cache.NodeCacheEntry{
		mkEntry(t, "93.184.218.1", "HK", nil),
		mkEntry(t, "93.184.218.1", "HK", nil),
		mkEntry(t, "93.184.218.1", "HK", nil),
	}
	if got := capByEgress(entries, currentSelection()); len(got) != 3 {
		t.Fatalf("cap 0 must not drop anything, kept %d of 3", len(got))
	}
}

// An open Worker loses every entry; a degraded one keeps one per (Worker,
// region). The breaker is account-level and must never act pool-wide: the
// earlier version dropped every CF- node as soon as one Worker opened.
func TestApplyWorkerBreakerIsPerWorker(t *testing.T) {
	broken := mkEntry(t, "104.18.1.1", "HK", map[string]any{"servername": "broken.example"})
	broken2 := mkEntry(t, "104.18.1.2", "HK", map[string]any{"servername": "broken.example"})
	healthy := mkEntry(t, "104.18.2.1", "HK", map[string]any{"servername": "healthy.example"})
	// Cache-verified Worker entries: the breaker attributes these by
	// SNI (b07a-02).
	broken.WorkerEntry = true
	broken2.WorkerEntry = true
	healthy.WorkerEntry = true

	got := applyWorkerBreaker(
		[]*cache.NodeCacheEntry{broken, broken2, healthy},
		map[string]struct{}{"broken.example": {}},
		nil,
	)
	if len(got) != 1 || got[0] != healthy {
		t.Fatalf("open Worker must lose all its entries while others survive; got %d nodes", len(got))
	}

	// Degraded keeps one representative per (Worker, region).
	got = applyWorkerBreaker(
		[]*cache.NodeCacheEntry{broken, broken2, healthy},
		nil,
		map[string]struct{}{"broken.example": {}},
	)
	if len(got) != 2 {
		t.Fatalf("degraded Worker should keep 1 of 2 entries plus the healthy one, got %d", len(got))
	}
}

// entrySNI never falls back to the server: a node belongs to a Worker only when
// it actually presents that SNI.
func TestEntrySNIDoesNotFallBackToServer(t *testing.T) {
	noSNI := mkEntry(t, "93.184.218.9", "HK", nil)
	if got := entrySNI(noSNI); got != "" {
		t.Fatalf("entrySNI = %q, want empty for a node with no servername", got)
	}
	withSNI := mkEntry(t, "93.184.218.9", "HK", map[string]any{"servername": "w.example"})
	if got := entrySNI(withSNI); got != "w.example" {
		t.Fatalf("entrySNI = %q, want w.example", got)
	}
}
