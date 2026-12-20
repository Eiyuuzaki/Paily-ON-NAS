package handler

import "testing"

func TestNormalizeCFRole(t *testing.T) {
	tests := []struct {
		input string
		want  string
		bad   bool
	}{
		{"main", "main", false},
		{" MAIN ", "main", false},
		{"asset", "asset", false},
		{" ASSET ", "asset", false},
		{"backup", "backup", false},
		{" BACKUP ", "backup", false},
		{"primary", "main", false},
		{"", "backup", false},
		{"invalid", "", true},
	}
	for _, tt := range tests {
		got, err := normalizeCFRole(tt.input)
		if (err != nil) != tt.bad || got != tt.want {
			t.Errorf("normalizeCFRole(%q) = (%q, %v), want (%q, bad=%v)", tt.input, got, err, tt.want, tt.bad)
		}
	}
}
