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
		{"104.19.0.1", "dcf1.example.workers.dev", true, true},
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

// Audit 5-6: Worker-entry host matching uses the same normalisation and
// dot-boundary suffix rule as account attribution.
func TestHostMatchesNormalisationAndSuffix(t *testing.T) {
	if got := NormalizeHost("  Relay.Example.COM. "); got != "relay.example.com" {
		t.Fatalf("NormalizeHost = %q", got)
	}
	for _, tc := range []struct {
		host, pattern string
		want          bool
	}{
		{"relay.example.com", "relay.example.com", true},
		{"RELAY.example.com.", "relay.example.com", true},
		{"dcf1.example.workers.dev", "example.workers.dev", true},
		{"dcf1-example.pages.dev", "example.workers.dev", false},
		{"example.workers.dev.evil.com", "example.workers.dev", false},
		{"", "example.workers.dev", false},
		{"relay.example.com", "", false},
	} {
		if got := HostMatches(tc.host, tc.pattern); got != tc.want {
			t.Errorf("HostMatches(%q, %q) = %v, want %v", tc.host, tc.pattern, got, tc.want)
		}
	}
	// R12/A-6: node_hosts entries written with a leading dot (accepted
	// by cfhealth attribution) must match here too.
	if got := NormalizeHost(" .Relay.Example.COM. "); got != "relay.example.com" {
		t.Fatalf("NormalizeHost leading dot = %q", got)
	}
	if !HostMatches("relay.example.com", ".example.com") {
		t.Error("leading-dot pattern must match its subdomains")
	}
	if !IsWorkerEntry("203.0.113.7", "relay.example.com", true, map[string]struct{}{".example.com": {}}) {
		t.Error("leading-dot registered host must count as a Worker entry")
	}
	hosts := map[string]struct{}{"relay.example.com": {}}
	if !IsWorkerEntry("203.0.113.7", "x.relay.example.com.", true, hosts) {
		t.Error("subdomain of a registered host must count as a Worker entry")
	}
	if IsWorkerEntry("203.0.113.7", "x.relay.example.com", false, hosts) {
		t.Error("non-self-built source must not count as a Worker entry")
	}
}
