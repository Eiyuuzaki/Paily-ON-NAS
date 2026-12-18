package cfhealth

import (
	"encoding/json"
	"net"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

// NodeHost returns the host a node dials as seen by the service behind it: the
// TLS servername when the raw config carries one (a node dialling an entry IP
// still presents the Worker's hostname as SNI), otherwise the server when that
// is a hostname rather than an address. Empty means "no host to match on".
func NodeHost(raw, server string) string {
	if raw != "" {
		var m map[string]any
		if json.Unmarshal([]byte(raw), &m) == nil {
			for _, k := range []string{"servername", "sni", "host"} {
				if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
					return v
				}
			}
		}
	}
	if server != "" && net.ParseIP(server) == nil {
		return server
	}
	return ""
}

// MatchHost resolves which account serves host using the account-declared
// NodeHosts lists. Matching is case-insensitive, on the whole host or on a
// dot-separated suffix ("example.workers.dev" covers "dcf1.example.workers.dev");
// the longest matching pattern wins. An address, an empty host, or a tie between
// two different accounts yields false — attributing a node to the wrong owner is
// worse than leaving it unattributed, because the quota filter drops an owner's
// nodes when that account is exhausted.
func MatchHost(host string, accounts []model.CFAccount) (uuid.UUID, bool) {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" || net.ParseIP(h) != nil {
		return uuid.Nil, false
	}
	var best uuid.UUID
	bestLen := -1
	ambiguous := false
	for _, a := range accounts {
		if a.ID == uuid.Nil {
			continue
		}
		for _, p := range splitHosts(a.NodeHosts) {
			if h != p && !strings.HasSuffix(h, "."+p) {
				continue
			}
			switch {
			case len(p) > bestLen:
				bestLen = len(p)
				best = a.ID
				ambiguous = false
			case len(p) == bestLen && a.ID != best:
				ambiguous = true
			}
		}
	}
	if bestLen < 0 || ambiguous {
		return uuid.Nil, false
	}
	return best, true
}

// splitHosts normalises one account's NodeHosts list.
func splitHosts(csv string) []string {
	out := make([]string, 0, 4)
	for _, p := range strings.Split(csv, ",") {
		p = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(p)), ".")
		p = strings.TrimSuffix(p, ".")
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
