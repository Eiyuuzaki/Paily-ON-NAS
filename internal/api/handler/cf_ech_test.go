package handler

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

func TestECHEnabledValue(t *testing.T) {
	tests := []struct {
		raw  string
		want bool
	}{
		{"", true},
		{"0", false},
		{"1", true},
		{"2", true},
		{" 1 ", true},
		{"garbage", true},
		{"-1", true},
	}
	for _, tt := range tests {
		if got := echEnabledValue(tt.raw); got != tt.want {
			t.Errorf("echEnabledValue(%q) = %v, want %v", tt.raw, got, tt.want)
		}
	}
}

func TestDefaultECHEnabled(t *testing.T) {
	if got := model.DefaultConfigs["ech_enabled"]; got != "1" {
		t.Fatalf("DefaultConfigs[ech_enabled] = %q, want 1", got)
	}
}
