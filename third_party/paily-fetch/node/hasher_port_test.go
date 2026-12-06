package node

import "testing"

// The hash must not depend on whether a source spelled the port as a number
// or as a numeric string: a string used to hash as port 0.
func TestClashPortAcceptsNumericStrings(t *testing.T) {
	cases := map[any]int{443: 443, float64(8443): 8443, int64(2053): 2053, "9443": 9443, " 1234 ": 1234, "https": 0, nil: 0}
	for in, want := range cases {
		if got := clashPort(map[string]any{"port": in}); got != want {
			t.Errorf("clashPort(%v) = %d, want %d", in, got, want)
		}
	}
}
