package filter

import "testing"

func TestNormalizeRegion(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{input: "chn", want: "CN"},
		{input: "HKG", want: "HK"},
		{input: " hk ", want: "HK"},
		{input: "MAC", want: "MO"},
		{input: "PRK", want: "KP"},
		{input: "XXX", want: ""},
		{input: "C", want: ""},
		{input: "CHNA", want: ""},
		{input: "C1", want: ""},
		{input: "", want: ""},
		{input: "un", want: "UN"},
		{input: "twn", want: "TW"},
		// R11: non-ASCII letters that Unicode-fold into ASCII must not
		// normalize into a real region.
		{input: "ſg", want: ""},
		{input: "ſgp", want: ""},
		{input: "ıd", want: ""},
		{input: "ıdn", want: ""},
	}

	// F1-21: map known alpha-3 codes without passing unknown ones through.
	for _, tt := range tests {
		if got := NormalizeRegion(tt.input); got != tt.want {
			t.Errorf("NormalizeRegion(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestApplyAIGateAlpha3Regions(t *testing.T) {
	tests := []struct {
		region string
		want   bool
	}{
		{region: "CHN", want: false},
		{region: "JPN", want: true},
	}

	// F1-21: alpha-3 region evidence must not bypass the unsupported-region gate.
	for _, tt := range tests {
		t.Run(tt.region, func(t *testing.T) {
			streaming := map[string]bool{"access-chatgpt": true}
			ApplyAIGate(tt.region, streaming)
			if got := streaming["access-chatgpt"]; got != tt.want {
				t.Errorf("ApplyAIGate(%q): access-chatgpt = %v, want %v",
					tt.region, got, tt.want)
			}
		})
	}
}
