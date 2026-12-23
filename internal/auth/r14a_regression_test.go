package auth

import (
	"context"
	"testing"
	"time"
)

// R14/A2-1: the in-memory claim path must re-check expiry after taking the
// lock because the caller's now may already be stale while waiting.
func TestR14ClaimUsedRefreshMemoryRechecksExpiry(t *testing.T) {
	h := NewHandler("", "")
	expiresAt := time.Now().Add(-time.Second)
	now := expiresAt.Add(-time.Minute)
	claimed, err := h.claimUsedRefresh(context.Background(), "jti-r14-expired", expiresAt, now)
	if err != nil || claimed {
		t.Fatalf("claimUsedRefresh = %v, %v; want false, nil", claimed, err)
	}
}
