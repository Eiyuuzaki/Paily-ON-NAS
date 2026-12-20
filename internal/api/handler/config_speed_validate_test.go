package handler

import "testing"

// Audit B-M4: inverted speed thresholds silently zero the unmeasured pool
// (unusable above neutral) or deaden the gate/ceiling, so the cross-field
// validator must reject them. The direct call passes the complete
// effective map because cross-field rules run unconditionally (F1-5).
func TestValidateScoringCrossFieldsSpeedThresholds(t *testing.T) {
	base := map[string]string{
		"score_unmeasured_max":      "0.84",
		"score_speed_unusable_kbps": "400",
		"score_speed_neutral_kbps":  "1500",
		"score_speed_gate_kbps":     "8000",
		"score_speed_anchor_kbps":   "32000",
		"score_speed_mult_min":      "0.45",
		"score_speed_mult_max":      "1.15",
		"score_weight_latency":      "0.7",
		"score_weight_stability":    "0.3",
		"grade_s_min":               "0.85",
		"grade_a_min":               "0.78",
		"grade_b_min":               "0.60",
		"grade_c_min":               "0.35",
	}
	tests := []struct {
		name      string
		overrides map[string]string
		wantErr   string
	}{
		{name: "valid defaults"},
		{
			name:      "unusable above neutral",
			overrides: map[string]string{"score_speed_unusable_kbps": "1501"},
			wantErr:   "score_speed_unusable_kbps must be <= score_speed_neutral_kbps",
		},
		{
			name:      "unusable equals neutral",
			overrides: map[string]string{"score_speed_unusable_kbps": "1500"},
		},
		{
			name:      "gate below unusable",
			overrides: map[string]string{"score_speed_gate_kbps": "399"},
			wantErr:   "score_speed_gate_kbps must be 0 or > score_speed_unusable_kbps",
		},
		{
			name:      "gate equals unusable",
			overrides: map[string]string{"score_speed_gate_kbps": "400"},
			wantErr:   "score_speed_gate_kbps must be 0 or > score_speed_unusable_kbps",
		},
		{
			name:      "gate disabled",
			overrides: map[string]string{"score_speed_gate_kbps": "0"},
		},
		{
			name:      "anchor below neutral",
			overrides: map[string]string{"score_speed_anchor_kbps": "1499"},
			wantErr:   "score_speed_anchor_kbps must be > score_speed_neutral_kbps",
		},
		{
			name:      "anchor equals neutral",
			overrides: map[string]string{"score_speed_anchor_kbps": "1500"},
			wantErr:   "score_speed_anchor_kbps must be > score_speed_neutral_kbps",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := make(map[string]string, len(base))
			for key, value := range base {
				values[key] = value
			}
			for key, value := range tt.overrides {
				values[key] = value
			}
			err := validateScoringCrossFields(values)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateScoringCrossFields: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error %q", tt.wantErr)
			}
			if err.Error() != tt.wantErr {
				t.Fatalf("error = %q, want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// F1-5 regression: a persisted invalid combination (anchor <= neutral)
// must surface even when the update touches only score_unmeasured_max,
// whose cap check previously returned early and skipped the speed rules.
func TestValidateScoringConfigRechecksPersistedCrossFields(t *testing.T) {
	previous := map[string]string{
		"score_unmeasured_max":      "0.84",
		"score_speed_unusable_kbps": "400",
		"score_speed_neutral_kbps":  "1500",
		"score_speed_gate_kbps":     "8000",
		"score_speed_anchor_kbps":   "1000",
		"score_speed_mult_min":      "0.45",
		"score_speed_mult_max":      "1.15",
		"score_weight_latency":      "0.7",
		"score_weight_stability":    "0.3",
		"grade_s_min":               "0.85",
		"grade_a_min":               "0.78",
		"grade_b_min":               "0.60",
		"grade_c_min":               "0.35",
	}
	err := validateScoringConfig(previous, map[string]string{"score_unmeasured_max": "0.80"})
	const wantErr = "score_speed_anchor_kbps must be > score_speed_neutral_kbps"
	if err == nil {
		t.Fatalf("expected error %q", wantErr)
	}
	if err.Error() != wantErr {
		t.Fatalf("error = %q, want %q", err.Error(), wantErr)
	}
}

// Changing only neutral must cross-check against the stored peers, not just
// the incoming map.
func TestValidateScoringConfigNeutralChangeChecksEffectivePeers(t *testing.T) {
	previous := map[string]string{
		"score_speed_unusable_kbps": "400",
		"score_speed_neutral_kbps":  "1500",
		"score_speed_gate_kbps":     "8000",
		"score_speed_anchor_kbps":   "32000",
	}
	incoming := map[string]string{
		"score_speed_neutral_kbps": "399",
	}

	err := validateScoringConfig(previous, incoming)
	const wantErr = "score_speed_unusable_kbps must be <= score_speed_neutral_kbps"
	if err == nil {
		t.Fatalf("expected error %q", wantErr)
	}
	if err.Error() != wantErr {
		t.Fatalf("error = %q, want %q", err.Error(), wantErr)
	}
}
