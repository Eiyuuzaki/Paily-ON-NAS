package node

import "testing"

func TestExplicitECHRealityAndNativeShapes(t *testing.T) {
	tests := []struct {
		name       string
		clash      map[string]any
		wantOK     bool
		wantConfig bool
	}{
		{
			name: "nil reality opts falls through to legacy ECH",
			clash: map[string]any{
				"reality-opts": nil,
				"ech":          "+/8=",
			},
			wantOK:     true,
			wantConfig: true,
		},
		{
			name: "empty reality opts falls through to legacy ECH",
			clash: map[string]any{
				"reality-opts": map[string]any{},
				"ech":          "+/8=",
			},
			wantOK:     true,
			wantConfig: true,
		},
		{
			name: "non-empty reality opts suppresses ECH",
			clash: map[string]any{
				"reality-opts": map[string]any{"public-key": "fixture"},
				"ech":          "+/8=",
			},
		},
		{
			name: "reality security suppresses ECH",
			clash: map[string]any{
				"security": "reality",
				"ech":      "+/8=",
			},
		},
		{
			name: "nil native ECH opts falls through to legacy ECH",
			clash: map[string]any{
				"ech-opts": nil,
				"ech":      "+/8=",
			},
			wantOK:     true,
			wantConfig: true,
		},
		{
			name: "native ECH opts remain supported",
			clash: map[string]any{
				"ech-opts": map[string]any{
					"enable": true,
					"config": "+/8=",
				},
			},
			wantOK:     true,
			wantConfig: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ExplicitECH(tt.clash)
			if ok != tt.wantOK {
				t.Fatalf("ExplicitECH ok = %v, want %v", ok, tt.wantOK)
			}
			if tt.wantConfig && len(got.Config) == 0 {
				t.Fatal("ExplicitECH returned no config")
			}
		})
	}
}
