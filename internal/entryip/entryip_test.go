package entryip

import "testing"

// Audit C9: the representative address must lie inside the requested CIDR,
// including ranges too small to hold a .1 address.
func TestRepresentativeIPStaysInRange(t *testing.T) {
	cases := map[string]string{
		"104.19.0.0/24":    "104.19.0.1",
		"104.19.0.128/25":  "104.19.0.129",
		"104.19.0.5/32":    "104.19.0.5",
		"2606:4700::/32":   "2606:4700::1",
		"2606:4700::1/128": "2606:4700::1",
		"2606:4700::2/127": "2606:4700::3",
		"104.19.0.7":       "104.19.0.7",
		"104.19.0.255":     "",
		"not-a-cidr":       "",
	}
	for in, want := range cases {
		if got := representativeIP(in); got != want {
			t.Errorf("representativeIP(%q) = %q, want %q", in, got, want)
		}
	}
}
