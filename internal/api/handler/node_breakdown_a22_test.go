package handler

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/scoring"
)

func TestBreakdownToAPIPreservesCheckerTagAndScore(t *testing.T) {
	got := breakdownToAPI(scoring.Breakdown{
		Score: 0.42,
	}, "tag-b")

	if got.CheckerTag == nil {
		t.Fatal("CheckerTag is nil, want tag-b")
	}
	if got.Score == nil {
		t.Fatal("Score is nil, want 0.42")
	}
	if *got.CheckerTag != "tag-b" {
		t.Fatalf("breakdownToAPI(...).CheckerTag = %q, want %q", *got.CheckerTag, "tag-b")
	}
	if *got.Score != 0.42 {
		t.Fatalf("breakdownToAPI(...).Score = %v, want %v", *got.Score, 0.42)
	}
}
