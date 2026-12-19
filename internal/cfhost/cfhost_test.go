package cfhost

import "testing"

func TestIsWorkerHost(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"dcf1-example.pages.dev", true},
		{"dcf1.example.workers.dev", true},
		{"DCF1-EXAMPLE.PAGES.DEV", true},
		{" dcf1-example.pages.dev ", true},
		{"example.dpdns.org", false},
		{"www.cloudflare.com", false},
		{"myapp-g9bt.go.altare.global", false},
		// 后缀边界：没有点分隔的 xxxpages.dev / xxxworkers.dev 不是平台子域
		{"notpages.dev", false},
		{"notworkers.dev", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsWorkerHost(c.host); got != c.want {
			t.Errorf("IsWorkerHost(%q) = %v, want %v", c.host, got, c.want)
		}
	}
}

func TestIsWorkerEntry(t *testing.T) {
	hosts := map[string]struct{}{"relay.example.com": {}}
	cases := []struct {
		server, sni string
		selfBuilt   bool
		want        bool
	}{
		{"104.19.0.1", "relay.example.com", true, true},
		{"104.19.0.1", "RELAY.example.com", true, true},
		{"104.19.0.1", "abc.workers.dev", true, true},
		{"104.19.0.1", "relay.example.com", false, false},
		{"relay.example.com", "relay.example.com", true, false}, // server must be an IP
		{"104.19.0.1", "", true, false},
		{"104.19.0.1", "other.example.com", true, false},
		{"2606:4700::1", "relay.example.com", true, true},
	}
	for _, c := range cases {
		if got := IsWorkerEntry(c.server, c.sni, c.selfBuilt, hosts); got != c.want {
			t.Errorf("IsWorkerEntry(%q, %q, %v) = %v, want %v", c.server, c.sni, c.selfBuilt, got, c.want)
		}
	}
}
