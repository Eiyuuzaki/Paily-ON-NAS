package checker

import "testing"

// entry_colo may only reach siblings that themselves dial a Cloudflare Worker.
//
// The colo is measured where a Worker terminated the request; only there does
// the edge equal the exit. A sibling whose SNI is an ordinary domain forwards on
// and leaves from somewhere else, so inheriting the verdict gives it a region it
// never demonstrated.
//
// Measured 2026-12-05: Altare-SG-NRT-XHTTP shared 43.206.13.49 with CF-TG3-NRT-07,
// inherited its JP verdict, and appeared as JP in the subscription while its real
// egress was 172.241.7.161 with cf-ray colo SIN.
func TestShouldPropagateToSiblings(t *testing.T) {
	cases := []struct {
		name             string
		source           string
		siblingDialsWork bool
		want             bool
	}{
		{"entry_colo to a Worker sibling", "entry_colo", true, true},
		{"entry_colo to a non-Worker sibling", "entry_colo", false, false},
		{"native_egress is exit-measured, always propagates", "native_egress", false, true},
		{"native_egress to a Worker sibling", "native_egress", true, true},
		{"legacy_egress always propagates", "legacy_egress", false, true},
		{"inbound_mmdb always propagates", "inbound_mmdb", false, true},
	}
	for _, c := range cases {
		if got := shouldPropagateToSiblings(c.source, c.siblingDialsWork); got != c.want {
			t.Errorf("%s: shouldPropagateToSiblings(%q, %v) = %v, want %v",
				c.name, c.source, c.siblingDialsWork, got, c.want)
		}
	}
}
