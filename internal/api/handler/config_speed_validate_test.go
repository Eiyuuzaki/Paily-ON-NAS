package handler

import "testing"

// Audit B-M4: inverted speed thresholds silently zero the unmeasured pool
// (unusable above neutral) or deaden the gate/ceiling, so the cross-field
// validator must reject them.
func TestValidateScoringCrossFieldsSpeedThresholds(t *testing.T) {
	tests := []struct {
		name     string
		unusable string
		neutral  string
		gate     string
		anchor   string
		wantErr  string
	}{
		{
			name:     "valid defaults",
			unusable: "400",
			neutral:  "1500",
			gate:     "8000",
			anchor:   "32000",
		},
		{
			name:     "unusable above neutral",
			unusable: "1501",
			neutral:  "1500",
			gate:     "8000",
			anchor:   "32000",
			wantErr:  "score_speed_unusable_kbps must be <= score_speed_neutral_kbps",
		},
		{
			name:     "unusable equals neutral",
			unusable: "1500",
			neutral:  "1500",
			gate:     "8000",
			anchor:   "32000",
		},
		{
			name:     "gate below unusable",
			unusable: "400",
			neutral:  "1500",
			gate:     "399",
			anchor:   "32000",
			wantErr:  "score_speed_gate_kbps must be 0 or > score_speed_unusable_kbps",
		},
		{
			name:     "gate equals unusable",
			unusable: "400",
			neutral:  "1500",
			gate:     "400",
			anchor:   "32000",
			wantErr:  "score_speed_gate_kbps must be 0 or > score_speed_unusable_kbps",
		},
		{
			name:     "gate disabled",
			unusable: "400",
			neutral:  "1500",
			gate:     "0",
			anchor:   "32000",
		},
		{
			name:     "anchor below neutral",
			unusable: "400",
			neutral:  "1500",
			gate:     "8000",
			anchor:   "1499",
			wantErr:  "score_speed_anchor_kbps must be > score_speed_neutral_kbps",
		},
		{
			name:     "anchor equals neutral",
			unusable: "400",
			neutral:  "1500",
			gate:     "8000",
			anchor:   "1500",
			wantErr:  "score_speed_anchor_kbps must be > score_speed_neutral_kbps",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateScoringCrossFields(map[string]string{
				"score_speed_unusable_kbps": tt.unusable,
				"score_speed_neutral_kbps":  tt.neutral,
				"score_speed_gate_kbps":     tt.gate,
				"score_speed_anchor_kbps":   tt.anchor,
			})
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
