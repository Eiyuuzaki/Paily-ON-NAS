package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

// R12/C-01: the ingest DNS guard collected hosts in feed spelling
// (EVIL.example / evil.example.) while the verdict lookup used the
// normalized server, so uppercase/trailing-dot spellings of a
// reserved-resolving name were admitted, and a DNS failure under such a
// spelling lost the prune protection for the existing mapping. The stub
// resolver answers by normalized name, like real DNS (case-insensitive,
// trailing dot equivalent), so the guard verdict exists under either
// spelling — only the keying was wrong.
func stubLookupHost(t *testing.T, answers map[string][]string, failures map[string]bool) {
	t.Helper()
	original := lookupHost
	t.Cleanup(func() { lookupHost = original })
	lookupHost = func(_ context.Context, host string) ([]string, error) {
		key := strings.TrimSuffix(strings.ToLower(host), ".")
		if failures[key] {
			return nil, errors.New("lookup failed")
		}
		if addrs, ok := answers[key]; ok {
			return addrs, nil
		}
		// Runs on a reservedHosts worker goroutine: Errorf, never Fatalf.
		t.Errorf("unexpected host lookup: %s", host)
		return nil, errors.New("unexpected host")
	}
}

func TestIngestGuardRejectsUppercaseAndTrailingDotReserved(t *testing.T) {
	stubLookupHost(t, map[string][]string{"evil.example": {"127.0.0.1"}}, nil)
	for _, spelling := range []string{"EVIL.example", "evil.example.", "Evil.Example."} {
		t.Run(spelling, func(t *testing.T) {
			db := r11OpenDB(t)
			src := r11Source(t, db, 1)
			feed := []json.RawMessage{
				json.RawMessage(`{"name":"e","type":"http","server":"` + spelling + `","port":443,"username":"u1","password":"p1"}`),
				json.RawMessage(`{"name":"g","type":"http","server":"8.8.8.8","port":443,"username":"u2","password":"p2"}`),
			}
			if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, feed); err != nil {
				t.Fatal(err)
			}
			var evil int64
			if err := db.Model(&model.Node{}).Where("server = ?", "evil.example").Count(&evil).Error; err != nil {
				t.Fatal(err)
			}
			if evil != 0 {
				t.Fatalf("reserved-resolving node admitted under spelling %q", spelling)
			}
			var good int64
			if err := db.Model(&model.Node{}).Where("server = ?", "8.8.8.8").Count(&good).Error; err != nil {
				t.Fatal(err)
			}
			if good != 1 {
				t.Fatalf("public node count = %d, want 1", good)
			}
		})
	}
}

func TestIngestGuardFailedUppercaseKeepsOldMapping(t *testing.T) {
	stubLookupHost(t, nil, map[string]bool{"flaky.example": true})
	db := r11OpenDB(t)
	src := r11Source(t, db, 1)
	oldID := r11Node(t, db, src, "flaky.example", 443, "old-user")

	// Same endpoint under an uppercase/trailing-dot spelling with rotated
	// credentials, DNS failing this round, plus an admitted node elsewhere
	// so the prune pass runs. The failed verdict must both refuse the new
	// entry and protect the old mapping (round 3 N2).
	feed := []json.RawMessage{
		json.RawMessage(`{"name":"f","type":"http","server":"FLAKY.example.","port":443,"username":"new-user","password":"p-new"}`),
		json.RawMessage(`{"name":"g","type":"http","server":"8.8.8.8","port":443,"username":"u2","password":"p2"}`),
	}
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, feed); err != nil {
		t.Fatal(err)
	}
	if !r11Mapped(t, db, src, oldID) {
		t.Fatal("old mapping pruned although its host failed DNS under a variant spelling")
	}
	var flaky int64
	if err := db.Model(&model.Node{}).Where("server = ?", "flaky.example").Count(&flaky).Error; err != nil {
		t.Fatal(err)
	}
	if flaky != 1 {
		t.Fatalf("flaky.example node count = %d, want 1 (DNS-failed entry must not be admitted)", flaky)
	}
}
