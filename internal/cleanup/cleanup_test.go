package cleanup

import (
	"testing"
	"time"
)

func TestMaxIntAndProbeCutoff(t *testing.T) {
	if got := maxInt(3, 7); got != 7 {
		t.Fatalf("maxInt(3, 7) = %d, want 7", got)
	}
	if got := maxInt(9, 2); got != 9 {
		t.Fatalf("maxInt(9, 2) = %d, want 9", got)
	}
	if got := maxInt(-1, -5); got != -1 {
		t.Fatalf("maxInt(-1, -5) = %d, want -1", got)
	}

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	want := now.Add(-probeEvidenceWindow)
	if got := probeCutoff(now); !got.Equal(want) {
		t.Fatalf("probeCutoff(%v) = %v, want %v", now, got, want)
	}
}
