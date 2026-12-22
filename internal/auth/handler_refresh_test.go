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

// R10: rolling back the used-mark (token issuance failed) makes the
// presented refresh token usable again without touching other marks.
func TestUnmarkUsedRefreshRollsBack(t *testing.T) {
	h := NewHandler("", "")
	now := time.Now()
	h.usedRefresh["presented"] = now.Add(time.Minute)
	h.usedRefresh["other"] = now.Add(time.Minute)

	h.unmarkUsedRefresh("presented")

	if _, ok := h.usedRefresh["presented"]; ok {
		t.Fatal("used-mark was not rolled back")
	}
	if _, ok := h.usedRefresh["other"]; !ok {
		t.Fatal("unrelated used-mark was removed")
	}
}
