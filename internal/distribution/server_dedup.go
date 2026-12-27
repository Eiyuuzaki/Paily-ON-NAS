package distribution

import (
	"net"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

// dedupeSameServer keeps at most one entry per (server, region) pair.
//
// Airport subscriptions routinely publish the same machine twice — 443 plus a
// spare 8443 that exists only so the client can fall back when 443 is blocked.
// Shipping both costs a second client url-test probe for zero added coverage,
// and the subscriber sees two "Vietnam" nodes that are one host. Measured
// 2026-12-01: 14.225.71.128 and 201.34.129.176 each shipped twice (443/8443).
//
// The region is part of the key on purpose: a multi-egress relay such as
// ptxlv6-02.78778m.cn exposes four ports that land on four different countries
// (SG/JP/US/HK). Those are genuinely four exits and must all survive.
//
// Preference inside a group is 443 first, then the lower latency: 443 is the
// port every client tries by default, so it is the one worth keeping when both
// answer. An entry whose port cannot be read never collapses with anything.
func dedupeSameServer(sel *selectionConfig, xs []*cache.NodeCacheEntry) []*cache.NodeCacheEntry {
	if len(xs) < 2 || !sel.SameServerDedup {
		return xs
	}
	best := make(map[string]int, len(xs)) // key -> index in out
	out := make([]*cache.NodeCacheEntry, 0, len(xs))
	for _, e := range xs {
		key := dedupeKey(e)
		if key == "" {
			out = append(out, e)
			continue
		}
		if idx, ok := best[key]; ok {
			if preferEntry(e, out[idx]) {
				out[idx] = e
			}
			continue
		}
		best[key] = len(out)
		out = append(out, e)
	}
	return out
}

// dedupeKey returns the dedupe group for a node, or "" when it has no identity
// (then it is never collapsed). The key includes the BACKEND service identity
// (SNI, transport route, protocol) besides server+region: two entries on the
// same host can dial different backends (a vless ws path vs a trojan SNI …)
// and merging them would drop a genuine service (P1-C). An entry whose port
// cannot be read has no verifiable identity and never collapses (C-L34).
func dedupeKey(e *cache.NodeCacheEntry) string {
	if e == nil || e.Server == "" {
		return ""
	}
	if _, ok := entryPort(e); !ok {
		return ""
	}
	return net.JoinHostPort(normalizeDedupeServer(e.Server), e.Region) + "|" +
		strings.ToLower(strings.TrimSuffix(entrySNI(e), ".")) + "|" + entryBackendIdentity(e) + "|" + e.Protocol
}

// normalizeDedupeServer folds equivalent server spellings: hostname
// case and trailing dot, and IP literal forms (IPv6 compression/case,
// IPv4-in-IPv6) via net.ParseIP's canonical text.
func normalizeDedupeServer(server string) string {
	s := strings.ToLower(strings.TrimSpace(server))
	s = strings.TrimSuffix(s, ".")
	if ip := net.ParseIP(strings.Trim(s, "[]")); ip != nil {
		return ip.String()
	}
	return s
}

// preferEntry reports whether candidate should replace current as the survivor
// of a (server, region) group. Source priority decides first: a paid 8443 is a
// better exit than a free 443 on the same host, and the dedupe exists to drop
// the host's spare dial, not to trade the user down. Within one priority 443
// wins, then lower latency, then higher score.
func preferEntry(candidate, current *cache.NodeCacheEntry) bool {
	if candidate.SourcePriority != current.SourcePriority {
		return candidate.SourcePriority > current.SourcePriority
	}
	cp, cok := entryPort(candidate)
	pp, pok := entryPort(current)
	if cok && pok && cp != pp {
		if cp == 443 {
			return true
		}
		if pp == 443 {
			return false
		}
	}
	candidateLatencyKnown := candidate.EffLatencyMs > 0
	currentLatencyKnown := current.EffLatencyMs > 0
	if candidateLatencyKnown != currentLatencyKnown {
		return candidateLatencyKnown
	}
	if candidateLatencyKnown && candidate.EffLatencyMs != current.EffLatencyMs {
		return candidate.EffLatencyMs < current.EffLatencyMs
	}
	return candidate.Score > current.Score
}

// entryPort reads the dial port out of the parsed clash map; ok=false when the
// entry exposes none.
func entryPort(e *cache.NodeCacheEntry) (int, bool) {
	if e == nil || e.ProxyNode == nil {
		return 0, false
	}
	p := clashIntField(e.ProxyNode.ClashMap(), "port")
	if p <= 0 {
		return 0, false
	}
	return p, true
}

// SetSameServerDedup toggles (server, region) collapsing. The runtime switch
// for dedupeSameServer (config dist_dedupe_same_server, default on) lives in
// the one selection snapshot: off restores the pre-2026-12-01 behaviour where
// dist_per_path_max alone bounded same-host multiplicity.
func SetSameServerDedup(on bool) {
	updateSelectionConfig(func(c *selectionConfig) { c.SameServerDedup = on })
}
