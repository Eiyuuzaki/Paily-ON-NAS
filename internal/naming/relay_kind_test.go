package naming

import "testing"

// The relay marker must mean "this node forwards to a Cloudflare Worker", not
// merely "this server is an IP".
//
// A plain HTTP proxy dials its own address and exits there; nothing is forwarded
// to Cloudflare, so the marker said nothing true. Measured 2026-12-05: 45 of 54
// HTTP nodes carried it, while only 231 of 528 non-Cloudflare IP nodes dialled a
// Worker at all.
func TestEntryKindRequiresWorkerSNI(t *testing.T) {
	cases := []struct {
		name   string
		server string
		sni    string
		want   string
	}{
		{"cloudflare anycast", "104.18.0.106", "", "cf"},
		{"cloudflare anycast ignores sni", "172.66.136.1", "example.com", "cf"},
		{"relay dialling a pages worker", "138.199.35.195", "dcf1-llieowell.pages.dev", "relay"},
		{"relay dialling a workers.dev script", "138.199.35.195", "dcf1.llieowell.workers.dev", "relay"},
		{"http proxy with no sni is a direct exit", "138.199.35.195", "", ""},
		{"http proxy with a foreign sni is a direct exit", "138.199.35.195", "bing.com", ""},
		{"hostname is neither", "myapp-g9bt.go.altare.global", "dcf1-llieowell.pages.dev", ""},
	}
	for _, c := range cases {
		if got := entryKind(c.server, c.sni); got != c.want {
			t.Errorf("%s: entryKind(%q, %q) = %q, want %q", c.name, c.server, c.sni, got, c.want)
		}
	}
}
