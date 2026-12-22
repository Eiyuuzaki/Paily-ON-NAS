package singbox

import (
	"math"
	"testing"
)

// R9-07: an overflowing float duration must be rejected, not wrapped
// into a negative duration string.
func TestDurationValueRejectsOverflowingFloat(t *testing.T) {
	for _, value := range []float64{1e100, math.Inf(1), math.NaN(), -1, 1.5} {
		if got, ok := durationValue(value); ok || got != "" {
			t.Fatalf("durationValue(%v) = (%q, %v), want empty and false", value, got, ok)
		}
	}
	if got, ok := durationValue(float64(30)); !ok || got != "30s" {
		t.Fatalf("durationValue(30) = (%q, %v), want 30s and true", got, ok)
	}
}
