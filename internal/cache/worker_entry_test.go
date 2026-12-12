package cache

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

func TestIsWorkerEntry(t *testing.T) {
	selfBuilt := []model.Source{{Origin: "self-built"}}
	apex := []model.Source{{Origin: "free-list", Identifier: "cf-apex-sub"}}
	airport := []model.Source{{Origin: "paid-airport"}}
	hosts := map[string]struct{}{"dcf1-llieowell.pages.dev": {}}

	cases := []struct {
		name   string
		server string
		sni    string
		srcs   []model.Source
		hosts  map[string]struct{}
		want   bool
	}{
		// The two entries that made HK ship six: non-CF name, real Worker SNI.
		{"scan-named worker", "104.16.157.237", "dcf1-llieowell.pages.dev", selfBuilt, hosts, true},
		{"registered custom domain", "104.16.157.237", "node.example.com", selfBuilt,
			map[string]struct{}{"node.example.com": {}}, true},
		{"apex subscription", "104.16.0.1", "dcf1.llieowell.workers.dev", apex, nil, true},
		{"pages.dev fallback for unregistered host", "104.16.0.1", "new-proj.pages.dev", selfBuilt, nil, true},
		// Our own VPS exits must stay out of the Worker bucket: the CF bucket has
		// no score floor, so a 0-scored Reality node would ship.
		{"self-built vps with decoy sni", "43.206.13.49", "www.cloudflare.com", selfBuilt, nil, false},
		{"self-built vps with platform sni", "43.206.13.49", "myapp-g9bt.go.altare.global", selfBuilt, nil, false},
		{"airport behind a worker-looking sni", "1.2.3.4", "x.pages.dev", airport, nil, false},
		{"hostname server is not a Worker entry", "node.example.com", "dcf1-llieowell.pages.dev", selfBuilt, hosts, false},
		{"no servername", "104.16.0.1", "", selfBuilt, nil, false},
	}
	for _, c := range cases {
		if got := isWorkerEntry(c.server, c.sni, c.srcs, c.hosts); got != c.want {
			t.Errorf("%s: isWorkerEntry = %v, want %v", c.name, got, c.want)
		}
	}
}
