package naming

import "testing"

// The edge-colo substitution is only valid when a Worker terminates the request.
//
// A Worker runs at the edge that accepted the connection and its sockets leave
// from that same edge, so the measured entry colo IS the exit. A node whose SNI
// is an ordinary domain merely transits Cloudflare and exits elsewhere, so its
// entry colo describes a hop rather than the exit.
//
// Measured 2026-12-05: Altare-SG-NRT-XHTTP dials an AWS Tokyo preferred-entry IP
// and lands on colo NRT, so it was labelled JP, while its real egress was
// 172.241.7.161 with cf-ray colo SIN.
func TestIsCFWorkerHost(t *testing.T) {
	cases := []struct {
		name string
		sni  string
		want bool
	}{
		{"pages project", "dcf1-llieowell.pages.dev", true},
		{"pages preview alias", "4de3650e.dcf1-llieowell.pages.dev", true},
		{"workers script", "dcf1.llieowell.workers.dev", true},
		{"uppercase is normalised", "DCF1.LLIEOWELL.PAGES.DEV", true},
		{"custom domain transit", "myapp-g9bt.go.altare.global", false},
		{"cloudflare apex", "www.cloudflare.com", false},
		{"empty", "", false},
		{"lookalike suffix", "evil-pages.dev.attacker.com", false},
	}
	for _, c := range cases {
		if got := IsCFWorkerHost(c.sni); got != c.want {
			t.Errorf("%s: IsCFWorkerHost(%q) = %v, want %v", c.name, c.sni, got, c.want)
		}
	}
}
