package node

import "testing"

// ClashPort accepts only integral numeric values in range. Strings and
// fractional values are deliberately not coerced into ports.
func TestClashPortAcceptsOnlyValidIntegerNumbers(t *testing.T) {
	cases := map[any]int{
		443:             443,
		float64(8443):   8443,
		int64(2053):     2053,
		"9443":          0,
		" 1234 ":        0,
		"https":         0,
		float64(443.5):  0,
		0:               0,
		65536:           0,
		-1:              0,
		nil:             0,
	}
	for in, want := range cases {
		if got := ClashPort(map[string]any{"port": in}); got != want {
			t.Errorf("ClashPort(%v) = %d, want %d", in, got, want)
		}
	}
}
