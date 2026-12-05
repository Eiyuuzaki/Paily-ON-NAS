package naming

import "testing"

// The edge-colo substitution is only valid for Cloudflare anycast dial targets.
//
// A relay forwards to Cloudflare from its own host, so the colo it lands on
// describes the hop it reached, not where traffic leaves. Gating that rule on a
// "CF-" name prefix let a relay inherit a sibling's verdict: on 2026-12-05
// Altare-SG-NRT-XHTTP dials 43.206.13.49 (AWS Tokyo, a preferred-entry IP) and
// was labelled JP, while its measured egress was 172.241.7.161 with colo SIN.
func TestIsCFAnycastRejectsRelayEntries(t *testing.T) {
	cases := []struct {
		name   string
		server string
		want   bool
	}{
		{"cloudflare anycast v4", "104.18.0.106", true},
		{"cloudflare anycast v4 second pool", "172.66.136.1", true},
		{"aws tokyo relay entry", "43.206.13.49", false},
		{"relay host", "47.84.59.83", false},
		{"hostname is not anycast", "myapp-g9bt.go.altare.global", false},
		{"empty", "", false},
	}
	for _, c := range cases {
		if got := IsCFAnycast(c.server); got != c.want {
			t.Errorf("%s: IsCFAnycast(%q) = %v, want %v", c.name, c.server, got, c.want)
		}
	}
}
