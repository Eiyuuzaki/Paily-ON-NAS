package response

import (
	"math"
	"testing"
)

func TestNewPaginationOverflowSafe(t *testing.T) {
	p := NewPagination(1, 20, math.MaxInt64)
	if p.TotalPages <= 0 {
		t.Fatalf("total pages overflowed: %d", p.TotalPages)
	}
	if got := NewPagination(1, 20, 0).TotalPages; got != 0 {
		t.Fatalf("empty total pages = %d", got)
	}
	if got := NewPagination(1, 20, 41).TotalPages; got != 3 {
		t.Fatalf("41/20 pages = %d, want 3", got)
	}
}
