package auth

import (
	"context"
	"testing"
	"time"
)

// R12/A-4: a refresh token claimed after its expiry must be refused,
// even when an earlier concurrent request already consumed it before
// expiry. Previously the expired used-mark was pruned and the same JTI
// claimed a second time, issuing two token pairs for one refresh token.
func TestClaimUsedRefreshRejectsExpiredClaim(t *testing.T) {
	now := time.Now()
	expiresAt := now.Add(time.Minute)

	// In-memory path.
	h := NewHandler("", "")
	claimed, err := h.claimUsedRefresh(context.Background(), "jti-memory", expiresAt, now)
	if err != nil || !claimed {
		t.Fatalf("first claim = %v, %v; want true, nil", claimed, err)
	}
	claimed, err = h.claimUsedRefresh(context.Background(), "jti-memory", expiresAt, expiresAt.Add(time.Second))
	if err != nil || claimed {
		t.Fatalf("post-expiry replay claim = %v, %v; want false, nil", claimed, err)
	}
	// A never-used but already-expired token is refused too.
	claimed, err = h.claimUsedRefresh(context.Background(), "jti-fresh-expired", expiresAt, expiresAt)
	if err != nil || claimed {
		t.Fatalf("expired fresh claim = %v, %v; want false, nil", claimed, err)
	}

	// Database path.
	db := openAuthTestDB(t)
	hd := NewHandler("", "")
	hd.db = db
	claimed, err = hd.claimUsedRefresh(context.Background(), "jti-db", expiresAt, now)
	if err != nil || !claimed {
		t.Fatalf("db first claim = %v, %v; want true, nil", claimed, err)
	}
	claimed, err = hd.claimUsedRefresh(context.Background(), "jti-db", expiresAt, expiresAt.Add(time.Second))
	if err != nil || claimed {
		t.Fatalf("db post-expiry replay claim = %v, %v; want false, nil", claimed, err)
	}
}
