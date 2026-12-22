package filter

import "testing"

func TestKnownAIRegionCount(t *testing.T) {
	if got := len(knownAIRegions); got != 250 {
		t.Fatalf("got %d distinct region codes, want 250 (249 ISO codes plus XK)", got)
	}
}

func TestApplyAIGateRegions(t *testing.T) {
	for _, tc := range []struct {
		region string
		want   bool
	}{
		{"ZZ", false},
		{"UN", false},
		{"US", true},
		{"PR", true},
		{"GL", true},
		{"BW", true},
		{"BJ", true},
		{"XK", true},
		{"XKX", true},
		{"", false},
		{"HK", false},
		{"HKG", false},
	} {
		streaming := map[string]bool{"access-chatgpt": true}
		ApplyAIGate(tc.region, streaming)
		if got, ok := streaming["access-chatgpt"]; !ok || got != tc.want {
			t.Errorf("ApplyAIGate(%q): got %v, want access-chatgpt=%t", tc.region, streaming, tc.want)
		}
	}
}
