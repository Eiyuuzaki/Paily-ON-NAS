package singbox

import "testing"

func TestRealityUsableR19(t *testing.T) {
	tests := []struct {
		name string
		opts any
		want bool
	}{
		{name: "string", opts: "x", want: false},
		{name: "empty slice", opts: []any{}, want: false},
		{name: "whitespace", opts: " ", want: true},
		{name: "empty map", opts: map[string]any{}, want: true},
		{name: "public key", opts: map[string]any{"public-key": "fixture"}, want: true},
		{name: "short id only", opts: map[string]any{"short-id": "01"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := realityUsable(map[string]any{"reality-opts": tt.opts})
			if got != tt.want {
				t.Errorf("realityUsable(reality-opts=%#v) = %t, want %t", tt.opts, got, tt.want)
			}
		})
	}
}

func TestToSingboxSOCKSRealityR19(t *testing.T) {
	base := map[string]any{"server": "example.com", "port": 1080}

	withReality := map[string]any{"server": "example.com", "port": 1080, "reality-opts": "x"}
	if got := toSingboxSOCKS(withReality, "t"); got != nil {
		t.Errorf("toSingboxSOCKS with unusable reality options = %#v, want nil", got)
	}

	if got := toSingboxSOCKS(base, "t"); got == nil {
		t.Error("toSingboxSOCKS without reality options = nil, want non-nil")
	}
}
