package distribution

import (
	"fmt"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func TestSelectRegionQuotaSharedLimits(t *testing.T) {
	type nodes = []*cache.NodeCacheEntry
	node := func(server string, port int, score float64, skip bool) *cache.NodeCacheEntry {
		t.Helper()
		name := fmt.Sprintf("%s:%d", server, port)
		raw := fmt.Sprintf(`{"name":%q,"type":"trojan","server":%q,"port":%d,"password":"test","tls":true,"skip-cert-verify":%t}`,
			name, server, port, skip)
		n, err := node.New(map[string]any{
			"name": name, "type": "trojan", "server": server, "port": port,
			"password": "test", "tls": true, "skip-cert-verify": skip,
		})
		if err != nil {
			t.Fatal(err)
		}
		return &cache.NodeCacheEntry{
			Region: "HK", Server: server, Protocol: "trojan",
			Raw: raw, Score: score, ProxyNode: n,
		}
	}

	secure := node("93.184.216.1", 443, 0.96, false)
	spare := node("93.184.216.1", 8443, 0.94, false)
	twin := node("93.184.216.1", 9443, 0.99, true)
	other := node("93.184.216.2", 443, 0.90, true)
	worker := node("93.184.216.1", 2053, 0.93, false)
	worker2 := node("93.184.216.1", 2083, 0.91, false)
	worker.WorkerEntry, worker2.WorkerEntry = true, true
	jp := node("93.184.216.1", 2087, 0.95, false)
	jp.Region = "JP"
	alternate := node("93.184.216.3", 443, 0.89, false)

	for _, tc := range []struct {
		name                   string
		in, want               nodes
		dedup                  bool
		egress, path, otherMax int
		fallback               string
	}{
		{
			name: "egress cap beats path cap with dedup disabled",
			in:   nodes{spare, secure}, want: nodes{secure},
			egress: 1, path: 2, otherMax: 2, fallback: "short",
		},
		{
			name: "secure spends the only path slot",
			in:   nodes{secure, twin}, want: nodes{secure},
			dedup: true, path: 1, otherMax: 2, fallback: "short",
		},
		{
			name: "full path skipped before topup cutoff without dedup",
			in:   nodes{secure, twin, other}, want: nodes{secure, other},
			path: 1, otherMax: 2, fallback: "short",
		},
		{
			name: "secure server dedup applies to topup without count caps",
			in:   nodes{secure, twin, other}, want: nodes{secure, other},
			dedup: true, otherMax: 2, fallback: "short",
		},
		{
			name: "server dedup includes worker picks",
			in:   nodes{worker, twin, other}, want: nodes{worker, other},
			dedup: true, otherMax: 1, fallback: "short",
		},
		{
			name: "none never tops up",
			in:   nodes{secure, other}, want: nodes{secure},
			dedup: true, otherMax: 2, fallback: "none",
		},
		{
			name: "zero limits do not truncate either bucket",
			in:   nodes{secure, spare, twin}, want: nodes{secure, spare, twin},
			otherMax: 3, fallback: "short",
		},
		{
			name: "worker spends one path slot before secure and topup",
			in:   nodes{worker, spare, secure, twin, other}, want: nodes{worker, secure, other},
			path: 2, otherMax: 2, fallback: "short",
		},
		{
			name: "worker and secure exhaust shared egress before topup",
			in:   nodes{worker, secure, twin, other}, want: nodes{worker, secure, other},
			egress: 2, otherMax: 2, fallback: "short",
		},
		{
			name: "egress cap includes workers and resets per region",
			in:   nodes{worker2, worker, secure, twin, jp}, want: nodes{worker, jp},
			egress: 1, path: 3, otherMax: 2, fallback: "short",
		},
		{
			name: "round robin precedes regional cutoff",
			in:   nodes{spare, secure, alternate}, want: nodes{secure, alternate},
			path: 2, otherMax: 2, fallback: "short",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sel := &selectionConfig{SameServerDedup: tc.dedup, PerEgressCap: int32(tc.egress)}
			got := SelectRegionQuota(tc.in, sel, "all", 2, tc.otherMax, tc.path, false, false, tc.fallback)
			want := make(map[*cache.NodeCacheEntry]bool, len(tc.want))
			for _, e := range tc.want {
				want[e] = true
			}
			for _, n := range got {
				if !want[n.Entry] {
					t.Errorf("unexpected or duplicate node: %s", n.Entry.Raw)
				}
				delete(want, n.Entry)
			}
			for e := range want {
				t.Errorf("missing node: %s", e.Raw)
			}
		})
	}
}
