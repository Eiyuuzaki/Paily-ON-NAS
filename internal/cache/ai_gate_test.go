package cache

import "testing"

// P1-C: the AI gate filters the verdict at read time instead of rewriting the
// historical measurement rows.
func TestApplyAIGateClearsUnsupportedRegion(t *testing.T) {
	tests := []struct {
		name   string
		region string
		want   bool
	}{
		{"unrecognized", "XYZ", false},
		{"empty", "", false},
		{"unknown", "UN", false},
		{"normalized_unsupported", " cn ", false},
		{"malformed", "C1", false},
		{"US", "US", true},
		{"JP", "JP", true},
		{"alpha3", "usa", true},
		{"CN", "CN", false},
		{"HK", "HK", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := map[string]bool{"access-chatgpt": true}
			applyAIGate(tt.region, s)
			if s["access-chatgpt"] != tt.want {
				t.Fatalf("applyAIGate(%q): access-chatgpt = %t, want %t", tt.region, s["access-chatgpt"], tt.want)
			}
		})
	}
	var nilMap map[string]bool
	applyAIGate("HK", nilMap) // must not panic
}
