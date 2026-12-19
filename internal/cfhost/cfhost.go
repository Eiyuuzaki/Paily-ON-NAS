// Package cfhost recognises hostnames served by Cloudflare Workers or Pages.
//
// It exists so that the "is this one of our Workers" test lives in exactly one
// place: both the checker's region logic and the cache's per-Worker quota need
// it, and naming already imports cache, so the helper cannot live in either of
// those packages. Custom domains are not recognised here by design; those are
// registered in cf_accounts.node_hosts and checked by the caller.
package cfhost

import (
	"net"
	"strings"
)

// IsWorkerHost reports whether host is a workers.dev or pages.dev hostname.
func IsWorkerHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	return strings.HasSuffix(h, ".workers.dev") || strings.HasSuffix(h, ".pages.dev")
}

// IsWorkerEntry reports whether an endpoint is one of our Worker entries:
// an IP server presenting a registered or platform Worker hostname as SNI,
// backed by a self-built source. The source condition arrives as a bool
// because callers establish it differently (the cache from loaded sources,
// the colo probe from its SQL filter) — the identity test itself must not
// drift between them (cross-audit X-colo).
func IsWorkerEntry(server, sni string, selfBuilt bool, hosts map[string]struct{}) bool {
	sni = strings.ToLower(strings.TrimSpace(sni))
	if sni == "" || net.ParseIP(strings.TrimSpace(server)) == nil {
		return false
	}
	if !selfBuilt {
		return false
	}
	if _, ok := hosts[sni]; ok {
		return true
	}
	return IsWorkerHost(sni)
}
