// Package distribution implements the region-proportional node selector (§5.4)
// and the GET /{format} distribution handler.
package distribution

import (
	"math"
	"net"
	"sort"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

// SelectedNode pairs a cache entry with its region-scoped sequence number.
type SelectedNode struct {
	Entry *cache.NodeCacheEntry
	SeqNo int    // 1-based within the region
	SeqID string // e.g. "hk01"
}

// commonRegions defines the preferred regions for the "common" preset.
var commonRegions = []string{"HK", "TW", "SG", "US", "JP"}

// CommonRegions returns a copy of the preset's preferred regions. Observability
// needs the same set the selector uses: the score floor applies only to the
// remaining regions, so a coverage page that ignores this overstates how much of
// the pool can actually be shipped.
func CommonRegions() []string {
	return append([]string(nil), commonRegions...)
}

func commonRegionSet() map[string]bool {
	m := make(map[string]bool, len(commonRegions))
	for _, r := range commonRegions {
		m[r] = true
	}
	return m
}

// perEgressCap bounds how many distributed nodes may share one egress
// identity. Without it, N entry IPs that all terminate on the same Worker
// are shipped as N distinct nodes: the client then health-checks all of
// them (url-test) and the checker probes all of them, and both draw from
// the Worker's single daily request quota. Measured 2026-11-13: 272 CF
// entry IPs -> one cfnew Worker exhausted its free 100k/day budget and
// every one of them went 429 at once. 0 disables the cap.
// DefaultPerEgressMax is how many nodes share one egress by default.
const DefaultPerEgressMax = 16

// SetPerEgressCap updates the cap (0 = unlimited). Called by the handler
// after reading distribute_per_egress_max from the configs table.
func SetPerEgressCap(n int) {
	if n < 0 {
		n = 0
	}
	if n > math.MaxInt32 {
		n = math.MaxInt32
	}
	updateSelectionConfig(func(c *selectionConfig) { c.PerEgressCap = int32(n) })
}

// otherMinScore is a quality floor for third-party (non-CF) exits only.
//
// The per-region count caps bound HOW MANY exits ship but say nothing about how
// good they are: region_other_max=16 means "take the best 16 there are", so a
// region whose whole non-CF pool is weak still ships 16 weak exits. Measured
// 2026-11-26: SG had 16 of 16 non-CF entries below score 0.85 (median 0.645,
// 373ms) while its CF half was fine; DE/NL shipped p90 latencies of 3.7s/1.9s.
// A floor is what removes that tail — dropping SG to the entries that clear the
// bar took it to 8 entries at median 0.920/86ms.
//
// CF nodes are deliberately exempt: they all hang off one Worker, so when the
// Worker degrades every CF score falls together and a shared floor would evict
// the entire CF half of the pool at once. 0 disables the floor.
// DefaultOtherMinScore is the third-party exit floor (0..1 score).
const DefaultOtherMinScore = 0.70

// fallbackMin is the score a region's BEST third-party entry must reach for the
// keep-one fallback to apply. The fallback exists so a region with an
// unremarkable pool still offers something instead of vanishing, but a region
// whose best entry is near-zero offers nothing usable: on 2026-11-26 the
// fallback alone kept EE at 0.061, PL at 0.114 and ES at 0.223, which a client
// can only ever fail to connect to. Below this bar the region is dropped whole.
// DefaultOtherFallbackMin is the minimum best-score for keeping a fallback node.
const DefaultOtherFallbackMin = 0.35

// DefaultSelfBuiltMinScore is the floor for self-built (origin=self-built) exits.
//
// The third-party floor exists to cut tails nobody here controls. A self-built
// exit is the opposite case: the machine is ours, and the score that gates it
// is latency-driven while its capacity is not. Measured 2026-11-29: a self-built
// Tokyo exit carried 4.1 MB/s (about the whole direct line) yet scored 0.407 and
// was dropped by the 0.70 floor. A separate, lower floor keeps such an exit
// shippable without opening the door to third-party junk.
const DefaultSelfBuiltMinScore = 0.35

// SetSelfBuiltMinScore sets the self-built floor (0 disables it).
func SetSelfBuiltMinScore(v float64) {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	updateSelectionConfig(func(c *selectionConfig) { c.SelfBuiltMinScore = v })
}

func currentSelfBuiltMinScore() float64 { return currentSelection().SelfBuiltMinScore }

// SetOtherFallbackMin updates the fallback bar (0 = always keep one).
func SetOtherFallbackMin(v float64) {
	if v < 0 {
		v = 0
	}
	updateSelectionConfig(func(c *selectionConfig) { c.FallbackMin = v })
}

func currentOtherFallbackMin() float64 { return currentSelection().FallbackMin }

// SetOtherMinScore updates the floor (0 = off). Called by the handler after
// reading dist_other_min_score from the configs table.
func SetOtherMinScore(v float64) {
	if v < 0 {
		v = 0
	}
	updateSelectionConfig(func(c *selectionConfig) { c.OtherMinScore = v })
}

func currentOtherMinScore() float64 { return currentSelection().OtherMinScore }

// applyOtherScoreFloor drops non-CF entries below the floor but never empties a
// region: when nothing clears the bar it keeps the single best-scoring entry, so
// a region that only has weak nodes still offers its best instead of vanishing
// from every subscription (IT's whole pool tops out at 0.588, PL at 0.692).
//
// Input order is preserved. Expects xs to be ranked already; the fallback picks
// by Score regardless of order.
// keepBest decides whether a class that is entirely below the floor may still
// contribute its single best entry. Callers pass false once the region already
// has a survivor from the other class, so a weak self-signed pool cannot pad a
// region that is already served.
func applyOtherScoreFloor(sel *selectionConfig, xs []*cache.NodeCacheEntry, keepBest bool) []*cache.NodeCacheEntry {
	min := sel.OtherMinScore
	selfMin := sel.SelfBuiltMinScore
	if (min <= 0 && selfMin <= 0) || len(xs) == 0 {
		return xs
	}
	kept := xs[:0]
	for _, e := range xs {
		floor := min
		if e.Origin == "self-built" {
			// Self-built entries use SelfBuiltMinScore exactly, even when
			// it is higher than OtherMinScore: the old selfMin<floor guard
			// meant a raised self-built floor silently never applied
			// (audit R11/A3). Zero disables the self-built floor.
			floor = selfMin
		}
		if e.Score >= floor {
			kept = append(kept, e)
		}
	}
	if len(kept) > 0 || !keepBest {
		return kept
	}
	best := xs[0]
	for _, e := range xs[1:] {
		if e.Score > best.Score {
			best = e
		}
	}
	// Even the fallback has a floor: keeping a 0.06 entry advertises a region
	// the client can never actually use. Nothing kept means the region drops
	// out of distribution entirely, which is the honest outcome.
	if minFallback := sel.FallbackMin; minFallback > 0 && best.Score < minFallback {
		return kept
	}
	return append(xs[:0], best)
}

// egressIdentity collapses nodes that resolve to the same upstream service.
// Only the "dial a bare IP, present a shared SNI" shape is collapsed: that
// is the CDN/Worker multi-entry pattern where hundreds of addresses are just
// entry points into one backend. Nodes whose server is a domain are left
// alone, because a domain normally identifies its own service (airport
// nodes reusing e.g. www.bing.com as a decoy SNI stay distinct).
func egressIdentity(e *cache.NodeCacheEntry) string {
	if e.ProxyNode != nil {
		m := e.ProxyNode.ClashMap()
		sni, _ := m["servername"].(string)
		if sni == "" {
			sni, _ = m["sni"].(string)
		}
		if sni != "" && net.ParseIP(e.Server) != nil {
			// Split the shared-Worker identity by measured exit region: all
			// entries share one Worker quota, but their egress clusters differ
			// per entry segment (HKG→HK, US-v6→US, Tokyo-v6→JP). One flat SNI
			// key made every region compete for the same 16 slots, evicting
			// 42ms HK exits in favour of US nodes with inflated scores
			// (2026-11-15: zero self-built HK in the HK group). Quota safety
			// is preserved per bucket: 3 regions × 16 ≪ 637 entries.
			return egressSNIIdentity(sni, e.Region)
		}
	}
	return "srv:" + e.Server
}

func egressSNIIdentity(sni, region string) string {
	return "sni:" + normalizeSNI(sni) + "|" + region
}

// normalizeSNI trims space, removes one trailing dot, and lowercases (R19).
func normalizeSNI(sni string) string {
	sni = strings.TrimSpace(sni)
	sni = strings.TrimSuffix(sni, ".")
	return strings.ToLower(sni)
}

// entrySNI returns the servername an entry presents. That is the Worker
// identity worker_health is keyed on, so it is what the breaker must match
// against. Unlike egressIdentity this never falls back to the server: a node
// belongs to a Worker only when it actually presents that SNI.
func entrySNI(e *cache.NodeCacheEntry) string {
	if e == nil || e.ProxyNode == nil {
		return ""
	}
	m := e.ProxyNode.ClashMap()
	if sni, _ := m["servername"].(string); sni != "" {
		return normalizeSNI(sni)
	}
	if sni, _ := m["sni"].(string); sni != "" {
		return normalizeSNI(sni)
	}
	return ""
}

func workerAttributionFor(server string, workerEntry bool, sni string) (string, bool) {
	if sni == "" {
		return "", false
	}
	if workerEntry || net.ParseIP(server) == nil {
		return sni, true
	}
	return "", false
}

// workerAttribution returns the SNI and whether the entry has sufficient
// evidence to be attributed to the Worker named by that SNI (b07a-02). A
// cache-verified WorkerEntry is always attributable. Domain-dialled
// entries retain the historical SNI attribution. Bare-IP entries are not
// attributable unless the cache verified them as Worker entries: a
// shared or forged SNI is not evidence the node used that Worker, and
// attributing it lets one open Worker drop unrelated nodes.
func workerAttribution(e *cache.NodeCacheEntry) (string, bool) {
	if e == nil {
		return "", false
	}
	return workerAttributionFor(e.Server, e.WorkerEntry, entrySNI(e))
}

func workerSNIInSet(sni string, workers map[string]struct{}) bool {
	_, ok := workers[normalizeSNI(sni)]
	return ok
}

// applyWorkerBreaker enforces per-Worker breaker state on a candidate list.
//
// A Worker is identified by the SNI it presents, which is what worker_health
// is keyed on. open Workers lose all their entries; degraded/half_open ones
// keep a single representative per (Worker, region) so a recovery stays
// visible. Workers named in neither set are untouched — the breaker is an
// account-level fact and must never act pool-wide. The earlier pool-wide
// version dropped every CF- node as soon as one Worker opened.
func applyWorkerBreaker(candidates []*cache.NodeCacheEntry, openWorkers, throttledWorkers map[string]struct{}) []*cache.NodeCacheEntry {
	if len(openWorkers) == 0 && len(throttledWorkers) == 0 {
		return candidates
	}
	out := make([]*cache.NodeCacheEntry, 0, len(candidates))
	for _, e := range candidates {
		if sni, attributed := workerAttribution(e); attributed && workerSNIInSet(sni, openWorkers) {
			continue
		}
		out = append(out, e)
	}
	if len(throttledWorkers) == 0 {
		return out
	}
	best := make(map[string]*cache.NodeCacheEntry)
	for _, e := range out {
		sni, attributed := workerAttribution(e)
		if !attributed || !workerSNIInSet(sni, throttledWorkers) {
			continue
		}
		key := sni + "|" + e.Region
		if cur, seen := best[key]; !seen || displayBefore(e, cur) {
			best[key] = e
		}
	}
	kept := make([]*cache.NodeCacheEntry, 0, len(out))
	for _, e := range out {
		sni, attributed := workerAttribution(e)
		if !attributed || !workerSNIInSet(sni, throttledWorkers) {
			kept = append(kept, e)
			continue
		}
		if best[sni+"|"+e.Region] == e {
			kept = append(kept, e)
		}
	}
	return kept
}

// capByEgress keeps at most perEgressCap nodes per egress identity,
// preferring the highest-scoring ones. Input order is preserved otherwise.
func capByEgress(entries []*cache.NodeCacheEntry, sel *selectionConfig) []*cache.NodeCacheEntry {
	limit := int(sel.PerEgressCap)
	if limit <= 0 || len(entries) == 0 {
		return entries
	}
	// Group by egress identity, keeping the best-scoring members so the cap
	// drops weak entry points rather than whichever happen to come last.
	groups := make(map[string][]*cache.NodeCacheEntry, 16)
	order := make([]string, 0, 16)
	for _, e := range entries {
		key := egressIdentity(e)
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], e)
	}
	keep := make(map[*cache.NodeCacheEntry]bool, len(entries))
	for _, key := range order {
		g := groups[key]
		if len(g) > limit {
			sort.SliceStable(g, func(i, j int) bool { return displayBefore(g[i], g[j]) })
			g = g[:limit]
		}
		for _, e := range g {
			keep[e] = true
		}
	}
	out := make([]*cache.NodeCacheEntry, 0, len(keep))
	for _, e := range entries {
		if keep[e] {
			out = append(out, e)
		}
	}
	return out
}

// renderableEntries filters before ranking and quota math: the handler cannot
// backfill a slot after discovering that its cached node failed to parse (C-L20).
func renderableEntries(entries []*cache.NodeCacheEntry) []*cache.NodeCacheEntry {
	out := make([]*cache.NodeCacheEntry, 0, len(entries))
	for _, e := range entries {
		if e == nil || e.ProxyNode == nil {
			continue
		}
		out = append(out, e)
	}
	return out
}

// The legacy preset selector (SelectWithPreset/collectCommon/collectAll and
// their quota helpers) was removed in R13/B-3: production selection is
// SelectRegionQuota (regionquota.go), and the legacy path carried quota
// defects that would have gone live if re-enabled.

func normaliseRegion(r string) string {
	r = strings.ToUpper(strings.TrimSpace(r))
	if r == "" {
		return "UN"
	}
	return r
}
