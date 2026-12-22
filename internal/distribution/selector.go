// Package distribution implements the region-proportional node selector (§5.4)
// and the GET /{format} distribution handler.
package distribution

import (
	"fmt"
	"math"
	"math/rand"
	"net"
	"sort"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/internal/naming"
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

// normalizeSNI folds the Worker identity to lowercase (S05-03): DNS
// names are case-insensitive, and worker_health stores the folded form.
func normalizeSNI(sni string) string {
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
		if cur, seen := best[key]; !seen || e.Score > cur.Score {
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

// SelectWithPreset is the main entry point for node selection.
//
//   - preset "common": HK/TW/SG/US/JP priority, fill from other then UN
//   - preset "all":    all regions proportional, UN fills last
//   - preset "other":  excludes common regions, then same as "all"
//
// Default (empty string) behaves as "common".
//
// priorityRatio controls how many of the distributed slots go to high-priority
// nodes (SourcePriority >= 1). 0.6 means 60% high-priority, 40% low-priority.
// If either tier is empty, no mixing is done and the normal algorithm runs.
func SelectWithPreset(entries []*cache.NodeCacheEntry, maxDistribute int, preset string, priorityRatio float64) []SelectedNode {
	entries = renderableEntries(entries)
	if len(entries) == 0 || maxDistribute <= 0 {
		return nil
	}
	sel := currentSelection()
	// Collapse duplicate entry points before any quota math: a single Worker
	// fronted by hundreds of IPs must not consume hundreds of client slots.
	entries = capByEgress(entries, sel)

	// Split by priority tier.
	var tier1, tier0 []*cache.NodeCacheEntry
	for _, e := range entries {
		if e.SourcePriority >= 1 {
			tier1 = append(tier1, e)
		} else {
			tier0 = append(tier0, e)
		}
	}

	// No mixing needed — all nodes are same tier.
	if len(tier1) == 0 || len(tier0) == 0 {
		return assembleOutput(selectByPreset(entries, maxDistribute, preset))
	}

	// Split quota between tiers.
	tier1Quota := int(float64(maxDistribute) * priorityRatio)
	if tier1Quota < 0 {
		tier1Quota = 0
	}
	if tier1Quota > maxDistribute {
		tier1Quota = maxDistribute
	}
	if tier1Quota > len(tier1) {
		tier1Quota = len(tier1)
	}

	// Select from high-priority tier first.
	tier1Selected := selectByPreset(tier1, tier1Quota, preset)
	remaining := maxDistribute - len(tier1Selected)

	// Fill rest from low-priority tier.
	var tier0Selected []*cache.NodeCacheEntry
	if remaining > 0 {
		tier0Selected = selectByPreset(tier0, remaining, preset)
	}

	// Combine and sort by priority first, then region, then score.
	combined := append(tier1Selected, tier0Selected...)
	return assembleOutputPriority(combined)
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

// selectByPreset dispatches to the correct collection mode.
func selectByPreset(entries []*cache.NodeCacheEntry, maxDistribute int, preset string) []*cache.NodeCacheEntry {
	switch preset {
	case "other":
		cs := commonRegionSet()
		filtered := make([]*cache.NodeCacheEntry, 0, len(entries))
		for _, e := range entries {
			if !cs[normaliseRegion(e.Region)] {
				filtered = append(filtered, e)
			}
		}
		return collectAll(filtered, maxDistribute)
	case "all":
		return collectAll(entries, maxDistribute)
	default: // "common"
		return collectCommon(entries, maxDistribute)
	}
}

// Select is kept for callers that do not specify a preset (defaults to "common").
func Select(entries []*cache.NodeCacheEntry, maxDistribute int) []SelectedNode {
	return SelectWithPreset(entries, maxDistribute, "common", 0.6)
}

// ── mode implementations ──────────────────────────────────────────────────────

// collectAll implements Mode B: proportional across non-UN, UN fills remainder.
func collectAll(entries []*cache.NodeCacheEntry, maxDistribute int) []*cache.NodeCacheEntry {
	var nonUN, unPool []*cache.NodeCacheEntry
	for _, e := range entries {
		if normaliseRegion(e.Region) == "UN" {
			unPool = append(unPool, e)
		} else {
			nonUN = append(nonUN, e)
		}
	}
	selected := collectProportional(nonUN, maxDistribute)
	if rem := maxDistribute - len(selected); rem > 0 {
		selected = append(selected, topNByScore(unPool, rem)...)
	}
	return selected
}

// collectCommon implements Mode A.
//
//  1. Filter to common regions; compute equal per-region quota.
//  2. Randomly sample within common-region pools to spread load.
//  3. Fill any common-region quota deficit from remaining common nodes at random.
//  4. If still < maxDistribute, fill from non-common non-UN by score.
//  5. If still < maxDistribute, fill from UN by score.
func collectCommon(entries []*cache.NodeCacheEntry, maxDistribute int) []*cache.NodeCacheEntry {
	cs := commonRegionSet()

	var commonPool, otherPool, unPool []*cache.NodeCacheEntry
	for _, e := range entries {
		r := normaliseRegion(e.Region)
		switch {
		case cs[r]:
			commonPool = append(commonPool, e)
		case r == "UN":
			unPool = append(unPool, e)
		default:
			otherPool = append(otherPool, e)
		}
	}

	targetCount := min(maxDistribute, len(commonPool))
	if targetCount == 0 {
		// No common-region nodes — fall back to all mode.
		return collectAll(entries, maxDistribute)
	}

	// Group common pool by region.
	regionMap := make(map[string][]*cache.NodeCacheEntry)
	for _, e := range commonPool {
		r := normaliseRegion(e.Region)
		regionMap[r] = append(regionMap[r], e)
	}
	activeRegions := make([]string, 0, len(regionMap))
	for r := range regionMap {
		activeRegions = append(activeRegions, r)
	}
	sortRegionsByNamingOrder(activeRegions)

	n := len(activeRegions)
	avg := targetCount / n

	// Assign quotas: first n-1 regions get avg, last absorbs remainder.
	quotas := make(map[string]int, n)
	assigned := 0
	for i, r := range activeRegions {
		if i == n-1 {
			quotas[r] = targetCount - assigned
		} else {
			quotas[r] = avg
			assigned += avg
		}
	}

	// Select per region; accumulate deficit and unselected common nodes.
	selected := make([]*cache.NodeCacheEntry, 0, targetCount)
	var commonRemaining []*cache.NodeCacheEntry
	totalDeficit := 0

	for _, r := range activeRegions {
		pool := regionMap[r]
		quota := quotas[r]
		got, deficit := selectFromPoolRandom(pool, quota)
		selected = append(selected, got...)
		totalDeficit += deficit

		// Collect unselected nodes from this region for deficit fill.
		gotSet := make(map[*cache.NodeCacheEntry]bool, len(got))
		for _, nd := range got {
			gotSet[nd] = true
		}
		for _, nd := range pool {
			if !gotSet[nd] {
				commonRemaining = append(commonRemaining, nd)
			}
		}
	}

	// Randomly spread any leftover common-region slots across the remaining
	// common nodes so common preset traffic does not concentrate on top scorers.
	if totalDeficit > 0 {
		selected = append(selected, randomSample(commonRemaining, totalDeficit)...)
	}

	// Fill from non-common non-UN if still short.
	if rem := maxDistribute - len(selected); rem > 0 {
		selected = append(selected, topNByScore(otherPool, rem)...)
	}

	// Fill from UN if still short.
	if rem := maxDistribute - len(selected); rem > 0 {
		selected = append(selected, topNByScore(unPool, rem)...)
	}

	return selected
}

// collectProportional distributes targetCount proportionally across regions.
func collectProportional(entries []*cache.NodeCacheEntry, maxDistribute int) []*cache.NodeCacheEntry {
	if len(entries) == 0 {
		return nil
	}

	regionMap := make(map[string][]*cache.NodeCacheEntry)
	for _, e := range entries {
		r := normaliseRegion(e.Region)
		regionMap[r] = append(regionMap[r], e)
	}
	regions := make([]string, 0, len(regionMap))
	for r := range regionMap {
		regions = append(regions, r)
	}
	sortRegionsByNamingOrder(regions)

	targetCount := min(maxDistribute, len(entries))
	quotas := computeQuotas(regionMap, regions, targetCount)

	selected := make([]*cache.NodeCacheEntry, 0, targetCount)
	var remaining []*cache.NodeCacheEntry
	totalDeficit := 0

	for _, r := range regions {
		pool := regionMap[r]
		quota := quotas[r]
		got, deficit := selectFromPool(pool, quota)
		selected = append(selected, got...)
		totalDeficit += deficit
		if deficit > 0 {
			gotSet := make(map[*cache.NodeCacheEntry]bool, len(got))
			for _, nd := range got {
				gotSet[nd] = true
			}
			for _, nd := range pool {
				if !gotSet[nd] {
					remaining = append(remaining, nd)
				}
			}
		}
	}

	// Fill proportional deficit with score-weighted sampling.
	if totalDeficit > 0 {
		selected = append(selected, weightedSample(remaining, totalDeficit)...)
	}
	return selected
}

// assembleOutput sorts collected nodes by region order then score desc,
// assigns SeqNo within each region.
func assembleOutput(nodes []*cache.NodeCacheEntry) []SelectedNode {
	regionMap := make(map[string][]*cache.NodeCacheEntry)
	for _, e := range nodes {
		r := normaliseRegion(e.Region)
		regionMap[r] = append(regionMap[r], e)
	}
	regions := make([]string, 0, len(regionMap))
	for r := range regionMap {
		regions = append(regions, r)
	}
	sortRegionsByNamingOrder(regions)

	var out []SelectedNode
	for _, r := range regions {
		pool := regionMap[r]
		sort.SliceStable(pool, func(i, j int) bool { return displayBefore(pool[i], pool[j]) })
		for seq, e := range pool {
			seqNo := seq + 1
			out = append(out, SelectedNode{
				Entry: e,
				SeqNo: seqNo,
				SeqID: seqID(r, seqNo),
			})
		}
	}
	return out
}

// assembleOutputPriority orders the selected nodes for display: regions in naming
// order, and inside each region strictly by score desc. SeqNo is per-region and
// therefore a true quality rank (see the sort comment below for why priority no
// longer participates).
func assembleOutputPriority(nodes []*cache.NodeCacheEntry) []SelectedNode {
	regionMap := make(map[string][]*cache.NodeCacheEntry)
	for _, e := range nodes {
		r := normaliseRegion(e.Region)
		regionMap[r] = append(regionMap[r], e)
	}

	// Sort regions by naming order.
	regions := make([]string, 0, len(regionMap))
	for r := range regionMap {
		regions = append(regions, r)
	}
	sortRegionsByNamingOrder(regions)

	var out []SelectedNode
	for _, r := range regions {
		pool := regionMap[r]
		// Score desc only: the sequence number must read as "best first".
		// Priority used to sort first here, which made a priority-2 node scoring
		// 0.760 (grade B) take JP 09 while a priority-0 node scoring 0.960
		// (grade S) took JP 10 — the number contradicted the quality it appeared
		// to rank (measured 2026-12-07). Priority still decides WHICH nodes ship
		// (SelectWithPreset splits the quota by tier) and the origin prefix
		// ([自建]/[付费]/[一手]) already shows where a node comes from, so ordering
		// by it here repeated the label and misled the reader. SliceStable keeps
		// equal scores use the same deterministic comparator as quota selection.
		sort.SliceStable(pool, func(i, j int) bool {
			return displayBefore(pool[i], pool[j])
		})
		for seq, e := range pool {
			seqNo := seq + 1
			out = append(out, SelectedNode{
				Entry: e,
				SeqNo: seqNo,
				SeqID: seqID(r, seqNo),
			})
		}
	}
	return out
}

// topNByScore returns up to n nodes with the highest scores.
func topNByScore(pool []*cache.NodeCacheEntry, n int) []*cache.NodeCacheEntry {
	if n <= 0 || len(pool) == 0 {
		return nil
	}
	sorted := make([]*cache.NodeCacheEntry, len(pool))
	copy(sorted, pool)
	sort.Slice(sorted, func(i, j int) bool { return displayBefore(sorted[i], sorted[j]) })
	if n > len(sorted) {
		n = len(sorted)
	}
	return sorted[:n]
}

// randomSample returns up to n nodes chosen uniformly at random.
func randomSample(pool []*cache.NodeCacheEntry, n int) []*cache.NodeCacheEntry {
	if n <= 0 || len(pool) == 0 {
		return nil
	}
	shuffled := append([]*cache.NodeCacheEntry(nil), pool...)
	rand.Shuffle(len(shuffled), func(i, j int) {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	})
	if n > len(shuffled) {
		n = len(shuffled)
	}
	return shuffled[:n]
}

// ── shared helpers ────────────────────────────────────────────────────────────

func normaliseRegion(r string) string {
	r = strings.ToUpper(strings.TrimSpace(r))
	if r == "" {
		return "UN"
	}
	return r
}

func seqID(region string, seq int) string {
	return fmt.Sprintf("%s%02d", strings.ToLower(region), seq)
}

// sortRegionsByNamingOrder sorts regions according to naming.RegionOrder.
// Unknown regions are ordered alphabetically after known ones.
func sortRegionsByNamingOrder(regions []string) {
	order := naming.RegionOrder()
	idx := make(map[string]int, len(order))
	for i, r := range order {
		idx[r] = i
	}
	sort.Slice(regions, func(i, j int) bool {
		ri, iok := idx[regions[i]]
		rj, jok := idx[regions[j]]
		switch {
		case iok && jok:
			return ri < rj
		case iok:
			return true
		case jok:
			return false
		default:
			return regions[i] < regions[j]
		}
	})
}

// computeQuotas distributes targetCount proportionally across regions using
// largest-remainder (Hamilton) allocation. The old round-per-region with the
// last region absorbing the residue overshot the target or handed the last
// region a negative quota once regions grew past a handful (six equal regions
// at target 4 assigned five before the last region even ran).
//
// In float64 the base sum can still exceed targetCount by one for
// astronomically large inputs (targetCount ≈ 9.007e15); the left-over loop
// then hands out nothing and the total lands one above — unreachable at
// production scale (~200), noted so "never exceeds" is not read as an
// unconditional float guarantee.
func computeQuotas(regionMap map[string][]*cache.NodeCacheEntry, regions []string, targetCount int) map[string]int {
	total := 0
	for _, r := range regions {
		total += len(regionMap[r])
	}
	quotas := make(map[string]int, len(regions))
	if total == 0 || targetCount <= 0 {
		return quotas
	}
	type share struct {
		region string
		base   int
		rem    float64
	}
	shares := make([]share, 0, len(regions))
	baseSum := 0
	for _, r := range regions {
		exact := float64(targetCount) * float64(len(regionMap[r])) / float64(total)
		base := int(exact)
		shares = append(shares, share{region: r, base: base, rem: exact - float64(base)})
		baseSum += base
	}
	// Hand the leftover slots to the largest fractional remainders, ties broken
	// by region name so repeated runs agree with each other.
	sorted := make([]share, len(shares))
	copy(sorted, shares)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].rem != sorted[j].rem {
			return sorted[i].rem > sorted[j].rem
		}
		return sorted[i].region < sorted[j].region
	})
	left := targetCount - baseSum
	for _, s := range sorted {
		if left <= 0 {
			continue
		}
		quotas[s.region]++
		left--
	}
	for _, s := range shares {
		quotas[s.region] += s.base
	}
	return quotas
}

// selectFromPool implements the three situations from §5.4.
func selectFromPool(pool []*cache.NodeCacheEntry, quota int) (selected []*cache.NodeCacheEntry, deficit int) {
	n := len(pool)
	if n == 0 {
		return nil, quota
	}
	// Situation A: pool ≤ quota → take all.
	if n <= quota {
		return append([]*cache.NodeCacheEntry(nil), pool...), quota - n
	}
	// Situation B: pool ≤ 1.5 × quota → deterministic top-N by score.
	if float64(n) <= float64(quota)*1.5 {
		sorted := append([]*cache.NodeCacheEntry(nil), pool...)
		sort.Slice(sorted, func(i, j int) bool { return displayBefore(sorted[i], sorted[j]) })
		return sorted[:quota], 0
	}
	// Situation C: pool > 1.5 × quota → Efraimidis-Spirakis A-Res weighted sampling.
	return weightedSample(pool, quota), 0
}

// selectFromPoolRandom is the common-preset variant: once a common region has
// more nodes than its quota, choose uniformly at random to avoid overloading
// the highest-scoring nodes on every request.
func selectFromPoolRandom(pool []*cache.NodeCacheEntry, quota int) (selected []*cache.NodeCacheEntry, deficit int) {
	n := len(pool)
	if n == 0 {
		return nil, quota
	}
	if n <= quota {
		return append([]*cache.NodeCacheEntry(nil), pool...), quota - n
	}
	return randomSample(pool, quota), 0
}

// reservoirItem pairs a node entry with its Efraimidis-Spirakis key.
type reservoirItem struct {
	entry *cache.NodeCacheEntry
	key   float64
}

// weightedSample uses the Efraimidis-Spirakis A-Res reservoir algorithm to
// draw k items from pool with probability proportional to max(score, 0.01).
func weightedSample(pool []*cache.NodeCacheEntry, k int) []*cache.NodeCacheEntry {
	if k <= 0 {
		return nil
	}
	if len(pool) <= k {
		return append([]*cache.NodeCacheEntry(nil), pool...)
	}

	heap := make([]reservoirItem, 0, k)

	for _, e := range pool {
		w := math.Max(e.Score, 0.01)
		u := rand.Float64()
		if u == 0 {
			u = 1e-10
		}
		key := math.Pow(u, 1.0/w)

		if len(heap) < k {
			heap = append(heap, reservoirItem{e, key})
			if len(heap) == k {
				sort.Slice(heap, func(i, j int) bool { return heap[i].key < heap[j].key })
			}
		} else if key > heap[0].key {
			heap[0] = reservoirItem{e, key}
			siftDownHeap(heap, 0)
		}
	}

	out := make([]*cache.NodeCacheEntry, len(heap))
	for i, h := range heap {
		out[i] = h.entry
	}
	return out
}

// siftDownHeap maintains the min-heap invariant for the key field.
func siftDownHeap(h []reservoirItem, i int) {
	n := len(h)
	for {
		smallest := i
		l, r := 2*i+1, 2*i+2
		if l < n && h[l].key < h[smallest].key {
			smallest = l
		}
		if r < n && h[r].key < h[smallest].key {
			smallest = r
		}
		if smallest == i {
			break
		}
		h[i], h[smallest] = h[smallest], h[i]
		i = smallest
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// SelectedNode pairs a cache entry with its region-scoped sequence number.
