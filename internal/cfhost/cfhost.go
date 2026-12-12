// Package cfhost recognises hostnames served by Cloudflare Workers or Pages.
//
// It exists so that the "is this one of our Workers" test lives in exactly one
// place: both the checker's region logic and the cache's per-Worker quota need
// it, and naming already imports cache, so the helper cannot live in either of
// those packages. Custom domains are not recognised here by design; those are
// registered in cf_accounts.node_hosts and checked by the caller.
package cfhost

import "strings"

// IsWorkerHost reports whether host is a workers.dev or pages.dev hostname.
func IsWorkerHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	return strings.HasSuffix(h, ".workers.dev") || strings.HasSuffix(h, ".pages.dev")
}
