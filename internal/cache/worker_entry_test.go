package cache

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

func TestIsWorkerEntry(t *testing.T) {
	selfBuilt := []model.Source{{Origin: "self-built"}}
	apex := []model.Source{{Origin: "free-list", Identifier: "cf-apex-sub"}}
	airport := []model.Source{{Origin: "paid-airport"}}
	hosts := map[string]struct{}{"dcf1-example.pages.dev": {}}

	cases := []struct {
		name   string
		server string
		sni    string
		srcs   []model.Source
		hosts  map[string]struct{}
		want   bool
	}{
		// The two entries that made HK ship six: non-CF name, real Worker SNI.
		{"scan-named worker", "192.0.2.1", "dcf1-example.pages.dev", selfBuilt, hosts, true},
		{"registered custom domain", "192.0.2.1", "node.example.com", selfBuilt,
			map[string]struct{}{"node.example.com": {}}, true},
		{"apex subscription", "192.0.2.2", "dcf1.example.workers.dev", apex, nil, true},
		{"pages.dev fallback for unregistered host", "192.0.2.2", "example.pages.dev", selfBuilt, nil, true},
		// Our own VPS exits must stay out of the Worker bucket: the CF bucket has
		// no score floor, so a 0-scored Reality node would ship.
		{"self-built vps with decoy sni", "192.0.2.3", "relay.example.invalid", selfBuilt, nil, false},
		{"self-built vps with platform sni", "192.0.2.3", "edge.example.invalid", selfBuilt, nil, false},
		{"airport behind a worker-looking sni", "192.0.2.4", "example.pages.dev", airport, nil, false},
		{"hostname server is not a Worker entry", "node.example.com", "dcf1-example.pages.dev", selfBuilt, hosts, false},
		{"no servername", "192.0.2.2", "", selfBuilt, nil, false},
	}
	for _, c := range cases {
		if got := isWorkerEntry(c.server, c.sni, c.srcs, c.hosts); got != c.want {
			t.Errorf("%s: isWorkerEntry = %v, want %v", c.name, got, c.want)
		}
	}
}
