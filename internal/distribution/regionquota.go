package distribution

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

// rawProxy is the subset of a Clash proxy config these helpers care about.
// Matching is done on the decoded values, never on the raw text: rewriting the
// JSON through jsonb (which the entry swap does) re-serialises it with spaces,
// and a substring test for `"name":"CF-` silently stopped recognising every
// self-built node, which let them bypass the per-Worker cap and starve other
// sources out of the region quotas (2026-11-17).
type rawProxy struct {
	Name           string `json:"name"`
	TLS            bool   `json:"tls"`
	SkipCertVerify bool   `json:"skip-cert-verify"`
	Cipher         string `json:"cipher"`
}

// parseRaw decodes the clash JSON subset. ok=false means the raw text could
// not be parsed at all; the returned struct is the partial decode.
func parseRaw(raw string) (rawProxy, bool) {
	var p rawProxy
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return p, false
		}
	}
	return p, true
}

// isCFEntry reports whether a node dials one of our own Workers, which puts it
// under the per-Worker cap (cf_per_worker_max) instead of the per-path one.
//
// Only the cache rebuild's WorkerEntry flag is an identity criterion: it is
// derived from cf_accounts.node_hosts plus the source origin. The CF- name
// prefix is display text and has been dropped from the gate — a third-party
// node could choose that name and inherit the CF bucket's exemptions (P1-C).
func isCFEntry(e *cache.NodeCacheEntry) bool {
	if e == nil {
		return false
	}
	return e.WorkerEntry
}

// isPlaintext reports whether the node's wire protocol carries no encryption
// on the hop the client dials. Judged per protocol:
//
//   - http/socks/socks5 encrypt the dialled hop when tls=true; without TLS
//     they carry plaintext;
//   - ss/ssr/trojan/hysteria/hysteria2/hy2/tuic/anytls/ssh/naive/wireguard
//     encrypt by construction (their clash configs carry no tls field — the
//     round-trip regression where trojan and wireguard were flagged plaintext
//     silently stripped them from every allowPlaintext=0 deployment);
//   - vless/vmess (and unknown protocols) carry TLS only when the raw config
//     says so; reality also sets tls=true;
//   - a raw JSON that fails to parse cannot distinguish encrypted from
//     plaintext, so it counts as plaintext.
func isPlaintext(e *cache.NodeCacheEntry) bool {
	parsed, ok := parseRaw(e.Raw)
	if !ok {
		return true
	}
	switch e.Protocol {
	case "http", "socks", "socks5":
		return !parsed.TLS
	case "ss", "ssr":
		// Encrypted by cipher, but a missing or "none" cipher ships raw bytes.
		c, ok := parseRaw(e.Raw)
		return !ok || c.Cipher == "" || strings.EqualFold(c.Cipher, "none")
	case "trojan", "hysteria", "hysteria2", "hy2", "tuic",
		"anytls", "ssh", "naive", "wireguard":
		return false
	default:
		return !parsed.TLS
	}
}

func isSkipCert(e *cache.NodeCacheEntry) bool {
	if e.Raw == "" {
		return false
	}
	// Fail closed on unparseable raw, symmetric with isPlaintext: a raw
	// that cannot be decoded cannot prove the cert is verified, so it must
	// not slip into the secure bucket past the self-signed gate (R11
	// group C).
	p, ok := parseRaw(e.Raw)
	return !ok || p.SkipCertVerify
}

func rankPick(xs []*cache.NodeCacheEntry) {
	sort.SliceStable(xs, func(i, j int) bool {
		if xs[i].SourcePriority != xs[j].SourcePriority {
			return xs[i].SourcePriority > xs[j].SourcePriority
		}
		if xs[i].Score != xs[j].Score {
			return xs[i].Score > xs[j].Score
		}
		return betterTie(xs[i], xs[j])
	})
}

// betterTie reports whether a ranks before b when their scores are equal.
//
// Score clamps at 1.0, so it stops ranking inside the top group. Measured
// 2026-12-06: 59 of 851 alive nodes tie at exactly 1.000 while spanning
// 44-279 ms and 7-512 Mbps. Falling through to the IP string then puts
// 121.166.130.112 (90 ms / 8 Mbps) ahead of 43.133.86.248 (71 ms / 25 Mbps)
// because "121" < "43" — a selection decided by address arithmetic instead of
// quality. Break the tie on the two metrics the score aggregates, and only then
// on the address (kept last so the order stays deterministic).
//
// Throughput goes first. A 2026-12-13 shadow run over the live pool kept the
// score/grade gates unchanged and, among equal scores, raised the Top20 median
// throughput from 6.6 MB/s to 31.4 MB/s while moving Top20 quality only from
// 0.924 to 0.905; Top100 throughput and quality did not move. Latency remains
// the second tiebreak, so equal-throughput nodes still prefer the lower-latency
// exit and the order stays deterministic after the throughput comparison.
func betterTie(a, b *cache.NodeCacheEntry) bool {
	if a.SpeedKbps != b.SpeedKbps {
		return a.SpeedKbps > b.SpeedKbps
	}
	// EffLatencyMs <= 0 means unknown (latest direct check failed or no
	// direct history): it must rank after every measured latency, not as
	// 0 ms ahead of them (cross-review P2-6).
	aKnown := a.EffLatencyMs > 0
	bKnown := b.EffLatencyMs > 0
	if aKnown != bKnown {
		return aKnown
	}
	if aKnown && a.EffLatencyMs != b.EffLatencyMs {
		return a.EffLatencyMs < b.EffLatencyMs
	}
	if a.Server != b.Server {
		return a.Server < b.Server
	}
	if a.Hash != b.Hash {
		return a.Hash < b.Hash
	}
	return a.ID.String() < b.ID.String()
}

func displayBefore(a, b *cache.NodeCacheEntry) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if a.SourcePriority != b.SourcePriority {
		return a.SourcePriority > b.SourcePriority
	}
	return betterTie(a, b)
}

func rankDisplay(xs []*cache.NodeCacheEntry) {
	sort.SliceStable(xs, func(i, j int) bool {
		return displayBefore(xs[i], xs[j])
	})
}

// regionAlreadyServed reports whether the self-signed bucket can serve this
// region by itself, i.e. it holds at least one entry that will actually ship.
// "Will ship" means it clears the third-party floor or the fallback bar — an
// entire bucket of sub-floor entries is not a survivor, so a region left with
// only those still deserves the secure fallback.
//
// Under selfSignedFallback "none" or otherMax <= 0 the bucket never ships, so
// it cannot be the region's survivor; treating it as one there stripped the
// secure bucket of its keep-one fallback and emptied regions that had a
// perfectly usable secure exit.
// regionAlreadyServed reports whether the region's third-party pool already
// holds an entry that the score FLOOR would keep. Only floor-level entries
// count as served (round 3 finding 分发 N4): a region whose best merely clears
// the fallback bar is NOT served — the keep-one floor pass must run for it, or
// the floor cuts its sub-floor entries with no keep-one and the region ships
// nothing although a usable exit exists.
func regionAlreadyServed(sel *selectionConfig, skipOther []*cache.NodeCacheEntry, selfSignedFallback string, otherMax int) bool {
	selfSignedFallback = normalizeSelfSignedFallback(selfSignedFallback)
	if len(skipOther) == 0 || selfSignedFallback == "none" || otherMax <= 0 {
		return false
	}
	if sel.OtherMinScore <= 0 && sel.SelfBuiltMinScore <= 0 {
		return true
	}
	for _, e := range skipOther {
		floor := sel.OtherMinScore
		if e.Origin == "self-built" {
			// Same exact self-built floor as applyOtherScoreFloor
			// (R11/A3): a raised SelfBuiltMinScore must apply here
			// too, or a self-built entry the floor pass will drop
			// still counts the region as already served.
			floor = sel.SelfBuiltMinScore
		}
		if e.Score >= floor {
			return true
		}
	}
	return false
}

// normalizeSelfSignedFallback maps any unrecognized fallback mode to
// "none" (b07a-04): a typo in configuration must fail closed, never
// silently enable self-signed topup.
func normalizeSelfSignedFallback(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "short", "empty", "none":
		return strings.ToLower(strings.TrimSpace(mode))
	default:
		return "none"
	}
}

// selfSignedTopup computes how many self-signed entries may fill the
// region quota. It never returns a negative or wrapping count
// (b07a-05): a non-positive quota or a quota already met means no topup.
func selfSignedTopup(fallback string, otherMax, secureOther, picked int) int {
	switch normalizeSelfSignedFallback(fallback) {
	case "short":
		if otherMax > secureOther {
			return otherMax - secureOther
		}
	case "empty":
		if picked == 0 && otherMax > 0 {
			return otherMax
		}
	}
	return 0
}

// withRegionEgressCap intersects two limits on the same identity; zero means unlimited.
func withRegionEgressCap(limit, perEgress int) int {
	if perEgress > 0 && (limit <= 0 || perEgress < limit) {
		return perEgress
	}
	return limit
}

func capPerEgressLimit(entries []*cache.NodeCacheEntry, limit int) []*cache.NodeCacheEntry {
	return capPerEgressAfter(entries, limit, nil)
}

// capPerEgressAfter charges only entries actually selected by earlier buckets
// in this region. Each eligible group still starts at its best candidate.
func capPerEgressAfter(entries []*cache.NodeCacheEntry, limit int, picked []*cache.NodeCacheEntry) []*cache.NodeCacheEntry {
	if limit <= 0 || len(entries) == 0 {
		return entries
	}
	used := make(map[string]int, len(picked))
	for _, e := range picked {
		used[egressIdentity(e)]++
	}
	groups := make(map[string][]*cache.NodeCacheEntry, 8)
	order := make([]string, 0, 8)
	for _, e := range entries {
		k := egressIdentity(e)
		if used[k] >= limit {
			continue
		}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], e)
	}
	// Rounds beyond the longest group append nothing; bound the loop by
	// the data, not by a config value that may be huge (audit 3-8).
	roundLimit := 0
	for _, k := range order {
		g := groups[k]
		rankPick(g)
		if remaining := limit - used[k]; remaining < len(g) {
			g = g[:remaining]
			groups[k] = g
		}
		if len(g) > roundLimit {
			roundLimit = len(g)
		}
	}
	// Round-robin the ranked groups instead of concatenating them (round 3
	// finding 分发 N3): the caller truncates the combined list to the region
	// quota, and a group sorted late used to lose every entry — including its
	// region-best — while earlier groups spent the whole budget.
	out := make([]*cache.NodeCacheEntry, 0, len(entries))
	for round := 0; round < roundLimit; round++ {
		for _, k := range order {
			g := groups[k]
			if round < len(g) {
				out = append(out, g[round])
			}
		}
	}
	return out
}

// dedupeTopup never lets a preferred port in the fallback bucket replace
// an already selected CF or secure node. Empty keys never participate.
func dedupeTopup(sel *selectionConfig, entries, picked []*cache.NodeCacheEntry) []*cache.NodeCacheEntry {
	entries = dedupeSameServer(sel, entries)
	if !sel.SameServerDedup || len(entries) == 0 || len(picked) == 0 {
		return entries
	}
	seen := make(map[string]struct{}, len(picked))
	for _, e := range picked {
		if key := dedupeKey(e); key != "" {
			seen[key] = struct{}{}
		}
	}
	out := entries[:0]
	for _, e := range entries {
		if _, ok := seen[dedupeKey(e)]; !ok {
			out = append(out, e)
		}
	}
	return out
}

type regionBlock struct {
	region string
	picked []*cache.NodeCacheEntry
	sum    float64
	avg    float64
}

// SelectRegionQuota: region-contiguous output, regions ordered by aggregate
// quality (sum of picked scores). Per region: CF capped per Worker
// (cfPerWorker), plus up to otherMax secure non-CF; self-signed tops up per
// selfSignedFallback ("short"=fill to otherMax, "empty"=only when region empty,
// "none"=never). Plaintext is dropped unless allowPlaintext. Paid/highest
// self-signed counts as secure when allowPaidSelfSigned.
//
// preset implements the API's selection presets (audit 3-1): "other" excludes
// the common regions entirely; "common" orders common-region blocks first so
// the total cap keeps them; "all" (and unknown values) keeps quality order.
// sel is the request's single selection-config generation (audit 3-2).
func SelectRegionQuota(candidates []*cache.NodeCacheEntry, sel *selectionConfig, preset string, cfPerWorker, otherMax, pathMax int, allowPaidSelfSigned, allowPlaintext bool, selfSignedFallback string) []SelectedNode {
	selfSignedFallback = normalizeSelfSignedFallback(selfSignedFallback)
	common := commonRegionSet()
	byRegion := make(map[string][]*cache.NodeCacheEntry, 32)
	for _, e := range renderableEntries(candidates) {
		if isPlaintext(e) && !allowPlaintext {
			continue
		}
		if e.Region == "" || e.Region == "UN" {
			continue
		}
		if preset == "other" && common[normaliseRegion(e.Region)] {
			continue
		}
		byRegion[e.Region] = append(byRegion[e.Region], e)
	}

	blocks := make([]regionBlock, 0, len(byRegion))
	for r, list := range byRegion {
		var cf, secureOther, skipOther []*cache.NodeCacheEntry
		for _, e := range list {
			switch {
			case isCFEntry(e):
				cf = append(cf, e)
			case isSkipCert(e) && !(e.SourcePriority >= 1 && allowPaidSelfSigned):
				skipOther = append(skipOther, e)
			default:
				secureOther = append(secureOther, e)
			}
		}
		// Both limits use egressIdentity. CF keeps its Worker limit instead
		// of pathMax, but its picks spend the later buckets' path budget.
		cfLimit := withRegionEgressCap(cfPerWorker, int(sel.PerEgressCap))
		otherLimit := withRegionEgressCap(pathMax, int(sel.PerEgressCap))
		cf = capPerEgressLimit(cf, cfLimit)
		rankPick(secureOther)
		// Quality floor before the count caps, so the slots that survive are the
		// good ones rather than "the best N of whatever exists" (see
		// applyOtherScoreFloor). CF is untouched on purpose.
		//
		// The keep-one fallback is gated on the WHOLE region, not this bucket: the
		// fallback exists so a region is not left with nothing, and a region whose
		// CF or self-signed half already survives needs no weak secure entry on
		// top. Bucket-scoped gating shipped exactly that on 2026-12-01: DE held 13
		// entries (0.72-0.81) yet still got a 0.617 secure node, because its
		// secure bucket happened to hold only that one entry and looked empty.
		regionHasSurvivor := len(cf) > 0 || regionAlreadyServed(sel, skipOther, selfSignedFallback, otherMax)
		secureOther = applyOtherScoreFloor(sel, secureOther, !regionHasSurvivor)
		// Same machine, second port: an airport publishing 443 + a spare 8443 is
		// one exit, not two. Collapsing here keeps the subscriber from seeing
		// duplicate regions and saves a client url-test probe per twin. Entries
		// whose region differs are left alone — a multi-egress relay's four ports
		// really are four countries.
		secureOther = dedupeSameServer(sel, secureOther)
		// Per-path cap for everything else too (2026-11-18). Measured on the live
		// pool: 208 shipped entries covered only 43 distinct paths, 94% of them
		// duplicated, because one host could fill a whole region's quota with
		// many ports or uuids of the same machine. Capping per path to 2 yields
		// 105 entries over 57 paths — fewer entries, MORE real redundancy, same
		// median latency.
		secureOther = capPerEgressAfter(secureOther, otherLimit, cf)
		if otherMax <= 0 {
			if len(cf) > 0 {
				secureOther = nil
			} else if len(secureOther) > 1 {
				secureOther = secureOther[:1]
			}
		} else if len(secureOther) > otherMax {
			secureOther = secureOther[:otherMax]
		}
		// A secure survivor, including keep-one, spends the region's fallback;
		// self-signed topup must not claim a second one (Astra-10).
		regionHasSurvivor = regionHasSurvivor || len(secureOther) > 0
		picked := append(append([]*cache.NodeCacheEntry{}, cf...), secureOther...)

		topup := selfSignedTopup(selfSignedFallback, otherMax, len(secureOther), len(picked))
		if topup > 0 && len(skipOther) > 0 {
			rankPick(skipOther)
			// Self-signed entries are the last resort (skip-cert-verify is the
			// project's "meaningless node" signal). They must clear the same
			// floor, or the topup simply refills the quota the floor just freed:
			// on 2026-11-26 the floor cut 16 weak exits from SG and topup put 14
			// of them back as http+skip-cert nodes averaging 0.585. A region that
			// already has a survivor (CF included) gets no weak self-signed padding:
			// gating on the secure bucket alone let a region with healthy CF
			// entries and no secure ones still ship sub-floor skip-cert nodes.
			skipOther = applyOtherScoreFloor(sel, skipOther, !regionHasSurvivor)
			// The self-signed bucket needs the same (server, region) collapse as
			// the secure one: nearly all airport twins carry skip-cert-verify,
			// so without this the 443/8443 duplicate survived every filter
			// (2026-12-01: 14.225.71.128 shipped twice).
			skipOther = dedupeTopup(sel, skipOther, picked)
			skipOther = capPerEgressAfter(skipOther, otherLimit, picked)
			n := topup
			if len(skipOther) < n {
				n = len(skipOther)
			}
			picked = append(picked, skipOther[:n]...)
		}
		if len(picked) == 0 {
			continue
		}
		rankDisplay(picked)
		var sum float64
		for _, e := range picked {
			sum += e.Score
		}
		blocks = append(blocks, regionBlock{region: r, picked: picked, sum: sum, avg: sum / float64(len(picked))})
	}

	sort.SliceStable(blocks, func(i, j int) bool {
		if preset == "common" {
			iCommon := common[normaliseRegion(blocks[i].region)]
			jCommon := common[normaliseRegion(blocks[j].region)]
			if iCommon != jCommon {
				return iCommon
			}
		}
		if blocks[i].sum != blocks[j].sum {
			return blocks[i].sum > blocks[j].sum
		}
		if blocks[i].avg != blocks[j].avg {
			return blocks[i].avg > blocks[j].avg
		}
		return blocks[i].region < blocks[j].region
	})

	out := make([]SelectedNode, 0, 256)
	for _, b := range blocks {
		lower := strings.ToLower(b.region)
		for i, e := range b.picked {
			out = append(out, SelectedNode{Entry: e, SeqNo: i + 1, SeqID: fmt.Sprintf("%s%02d", lower, i+1)})
		}
	}
	return out
}
