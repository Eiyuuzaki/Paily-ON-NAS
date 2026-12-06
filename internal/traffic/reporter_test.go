package traffic

import "testing"

// mihomo reports bytes since its own start, so a stored period is the
// difference between two polls, never the counter itself.
func TestPeriodBytes(t *testing.T) {
	cases := []struct {
		name       string
		seen       bool
		last       [2]int64
		upload     int64
		download   int64
		wantUp     int64
		wantDown   int64
		wantPeriod bool
	}{
		{"first sight only sets a baseline", false, [2]int64{}, 500, 900, 0, 0, false},
		{"steady traffic is the difference", true, [2]int64{500, 900}, 1200, 4000, 700, 3100, true},
		{"nothing moved is no period", true, [2]int64{500, 900}, 500, 900, 0, 0, false},
		{"counter went backwards after a mihomo restart", true, [2]int64{5000, 9000}, 20, 30, 0, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			up, down, ok := periodBytes(c.seen, c.last, mihomoProxy{Upload: c.upload, Download: c.download})
			if ok != c.wantPeriod || up != c.wantUp || down != c.wantDown {
				t.Fatalf("periodBytes = (%d, %d, %v), want (%d, %d, %v)", up, down, ok, c.wantUp, c.wantDown, c.wantPeriod)
			}
		})
	}
}
