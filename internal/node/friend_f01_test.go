package node

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

// F01: node writes fenced by a superseded content version must not touch
// the current subscription's mappings, in empty, non-empty, and failure
// forms; the current version still applies.
func TestUpsertVersionedStaleSkipped(t *testing.T) {
	db := r11OpenDB(t)
	src := r11Source(t, db, 1)
	if err := db.Model(&model.Source{}).Where("id = ?", src).
		Update("content_hash", "hash-b").Error; err != nil {
		t.Fatal(err)
	}
	existing := r11Node(t, db, src, "8.8.8.8", 443, "b-user")
	svc := NewUpsertService(db)
	ctx := context.Background()

	if err := svc.UpsertFromFetchResultVersioned(ctx, src, uuid.Nil, true, nil, "hash-a"); !errors.Is(err, model.ErrStaleContentVersion) {
		t.Fatalf("stale empty err = %v, want ErrStaleContentVersion", err)
	}
	feed := []json.RawMessage{
		json.RawMessage(`{"name":"a","type":"http","server":"1.1.1.1","port":443,"username":"a-user","password":"CHANGE_ME"}`),
	}
	if err := svc.UpsertFromFetchResultVersioned(ctx, src, uuid.Nil, true, feed, "hash-a"); !errors.Is(err, model.ErrStaleContentVersion) {
		t.Fatalf("stale non-empty err = %v, want ErrStaleContentVersion", err)
	}
	if err := svc.UpsertFromFetchResultVersioned(ctx, src, uuid.Nil, false, nil, "hash-a"); !errors.Is(err, model.ErrStaleContentVersion) {
		t.Fatalf("stale failure err = %v, want ErrStaleContentVersion", err)
	}
	if !r11Mapped(t, db, src, existing) {
		t.Fatal("current mapping deleted by stale result")
	}
	var added int64
	if err := db.Model(&model.Node{}).Where("server = ?", "1.1.1.1").Count(&added).Error; err != nil {
		t.Fatal(err)
	}
	if added != 0 {
		t.Fatal("stale snapshot node was ingested")
	}

	// Current version empty snapshot still clears mappings.
	if err := svc.UpsertFromFetchResultVersioned(ctx, src, uuid.Nil, true, nil, "hash-b"); err != nil {
		t.Fatal(err)
	}
	if r11Mapped(t, db, src, existing) {
		t.Fatal("current-version empty snapshot did not clear mapping")
	}
}
