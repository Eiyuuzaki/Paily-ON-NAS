package checker

import "testing"

func TestNormalizeRegionValueAlpha3(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{input: "chn", want: "CN"},
		{input: "HKG", want: "HK"},
		{input: "XXX", want: ""},
	}

	// F1-21: checker ingestion must use the shared alpha-3 normalization.
	for _, tt := range tests {
		if got := normalizeRegionValue(tt.input); got != tt.want {
			t.Errorf("normalizeRegionValue(%q) = %q, want %q",
				tt.input, got, tt.want)
		}
	}
}
