package paging

import "testing"

// Normalise is the single place page/limit are clamped. The upper bound on page
// matters as much as the lower one: (page-1)*limit with an unbounded page wraps
// into a negative OFFSET, which PostgreSQL rejects and which an in-memory slice
// panics on.
func TestNormalise(t *testing.T) {
	cases := []struct {
		name                string
		page, limit         int
		wantPage, wantLimit int
	}{
		{"zero values", 0, 0, 1, DefaultLimit},
		{"negative values", -5, -3, 1, DefaultLimit},
		{"normal", 3, 50, 3, 50},
		{"limit above max", 2, MaxLimit + 1, 2, MaxLimit},
		{"page above max", MaxPage + 1, 20, MaxPage, 20},
		{"absurd page", 1 << 40, 200, MaxPage, MaxLimit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page, limit := Normalise(tc.page, tc.limit)
			if page != tc.wantPage || limit != tc.wantLimit {
				t.Fatalf("Normalise(%d,%d) = (%d,%d), want (%d,%d)",
					tc.page, tc.limit, page, limit, tc.wantPage, tc.wantLimit)
			}
		})
	}
}

// The offset computed from clamped values must stay positive and fit in an int
// on the smallest supported platform (32-bit ARM NAS builds are 64-bit, but the
// guarantee is cheap to state).
func TestNormalisedOffsetStaysPositive(t *testing.T) {
	page, limit := Normalise(MaxPage, MaxLimit)
	offset := (page - 1) * limit
	if offset <= 0 {
		t.Fatalf("offset from clamped page=%d limit=%d is %d, want > 0", page, limit, offset)
	}
	if offset < (MaxPage-1)*1 {
		t.Fatalf("offset %d is implausibly small for page %d", offset, page)
	}
}
