package auth

import (
	"testing"
	"time"
)

func TestPruneUsedRefreshLocked(t *testing.T) {
	h := NewHandler("", "")
	now := time.Now()

	h.usedRefresh["expired"] = now.Add(-time.Second)
	h.usedRefresh["active"] = now.Add(time.Minute)

	h.refreshMu.Lock()
	h.pruneUsedRefreshLocked(now)
	h.refreshMu.Unlock()

	if _, ok := h.usedRefresh["expired"]; ok {
		t.Fatal("expired refresh token ID was not pruned")
	}
	if _, ok := h.usedRefresh["active"]; !ok {
		t.Fatal("unexpired refresh token ID was pruned")
	}
}
