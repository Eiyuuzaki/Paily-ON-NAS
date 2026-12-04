package naming

import "testing"

// The tag must render the node's own measured throughput, including the empty
// case (unmeasured) and the ">=10M drops the decimal" rule the template relies
// on for width.
func TestSpeedLabelFromNodeReading(t *testing.T) {
	cases := []struct {
		kbps int
		want string
	}{
		{0, ""},
		{-1, ""},
		{8000, "1.0M"},
		{2400, "0.3M"},
		{21019, "2.6M"},
		{80000, "10M"},
		{144000, "18M"},
	}
	for _, c := range cases {
		if got := speedLabel(c.kbps); got != c.want {
			t.Errorf("speedLabel(%d) = %q, want %q", c.kbps, got, c.want)
		}
	}
}
