package node

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

// F04: a credential rotation at a quota-saturated endpoint must not let an
// unrelated new node spend the old node's protocol slot while the old
// mapping is prune-protected, in either feed order.
func TestGateRotationReservationKeepsProtocolQuota(t *testing.T) {
	y := json.RawMessage(`{"name":"y","type":"ss","server":"1.1.1.1","port":443,"cipher":"aes-128-gcm","password":"CHANGE_ME"}`)
	rotated := json.RawMessage(`{"name":"x","type":"ss","server":"8.8.8.8","port":443,"cipher":"aes-128-gcm","password":"CHANGE_ME_ADMIN_PASSWORD"}`)
	for _, tc := range []struct {
		name string
		feed []json.RawMessage
	}{
		{name: "new node first", feed: []json.RawMessage{y, rotated}},
		{name: "rotation first", feed: []json.RawMessage{rotated, y}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := r11OpenDB(t)
			r14Config(t, db, "ingress_zero_yield_quota", "1")
			src := r11Source(t, db, 1)
			old := r14SSNode(t, db, src, "8.8.8.8", "old-1")

			if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, tc.feed); err != nil {
				t.Fatal(err)
			}
			if got := r14Mappings(t, db, src); got != 1 {
				t.Fatalf("mappings = %d, want 1 (protocol quota)", got)
			}
			var ssCount int64
			if err := db.Model(&model.Node{}).Where("protocol = ?", "ss").Count(&ssCount).Error; err != nil {
				t.Fatal(err)
			}
			if ssCount != 1 {
				t.Fatalf("ss nodes = %d, want 1", ssCount)
			}
			var yCount int64
			if err := db.Model(&model.Node{}).Where("server = ?", "1.1.1.1").Count(&yCount).Error; err != nil {
				t.Fatal(err)
			}
			if yCount != 0 {
				t.Fatal("unrelated new node spent the reserved slot")
			}
			if r11Mapped(t, db, src, old) {
				t.Fatal("old node mapping kept after successful rotation")
			}
			var rotatedCount int64
			if err := db.Model(&model.Node{}).Where(&model.Node{Server: "8.8.8.8", Password: "CHANGE_ME_ADMIN_PASSWORD"}).Count(&rotatedCount).Error; err != nil {
				t.Fatal(err)
			}
			if rotatedCount != 1 {
				t.Fatal("rotated replacement was not admitted")
			}
		})
	}
}

// F04: an endpoint truly removed from the snapshot reserves nothing; its
// slot frees for a new node and the old mapping is pruned.
func TestGateRemovedEndpointFreesProtocolQuota(t *testing.T) {
	db := r11OpenDB(t)
	r14Config(t, db, "ingress_zero_yield_quota", "1")
	src := r11Source(t, db, 1)
	old := r14SSNode(t, db, src, "8.8.8.8", "old-1")

	feed := []json.RawMessage{
		json.RawMessage(`{"name":"y","type":"ss","server":"1.1.1.1","port":443,"cipher":"aes-128-gcm","password":"CHANGE_ME"}`),
	}
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, feed); err != nil {
		t.Fatal(err)
	}
	if got := r14Mappings(t, db, src); got != 1 {
		t.Fatalf("mappings = %d, want 1", got)
	}
	if r11Mapped(t, db, src, old) {
		t.Fatal("removed endpoint mapping was kept")
	}
	var yCount int64
	if err := db.Model(&model.Node{}).Where("server = ?", "1.1.1.1").Count(&yCount).Error; err != nil {
		t.Fatal(err)
	}
	if yCount != 1 {
		t.Fatal("new node was not admitted into the freed slot")
	}
}

// F04: retrying the same inbox row reuses the stored admission and must
// not admit the previously rejected node or exceed the quota.
func TestGateRotationReservationInboxRetry(t *testing.T) {
	db := r11OpenDB(t)
	r14Config(t, db, "ingress_zero_yield_quota", "1")
	src := r11Source(t, db, 1)
	r14SSNode(t, db, src, "8.8.8.8", "old-1")
	inboxID := uuid.New()
	if err := db.Create(&model.FetchInbox{
		ID: inboxID, CreatedAt: time.Now(), SourceID: &src,
		Payload: []byte(`{}`), NextAttemptAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	feed := []json.RawMessage{
		json.RawMessage(`{"name":"y","type":"ss","server":"1.1.1.1","port":443,"cipher":"aes-128-gcm","password":"CHANGE_ME"}`),
		json.RawMessage(`{"name":"x","type":"ss","server":"8.8.8.8","port":443,"cipher":"aes-128-gcm","password":"CHANGE_ME_ADMIN_PASSWORD"}`),
	}
	svc := NewUpsertService(db)
	for attempt := 0; attempt < 2; attempt++ {
		if err := svc.UpsertFromFetchResult(context.Background(), src, inboxID, true, feed); err != nil {
			t.Fatal(err)
		}
		if got := r14Mappings(t, db, src); got != 1 {
			t.Fatalf("attempt %d mappings = %d, want 1", attempt, got)
		}
	}
	var yCount int64
	if err := db.Model(&model.Node{}).Where("server = ?", "1.1.1.1").Count(&yCount).Error; err != nil {
		t.Fatal(err)
	}
	if yCount != 0 {
		t.Fatal("retry admitted the rejected node")
	}
}

// F04: an unusable entry at the old endpoint still protects the old
// mapping, so its slot must be reserved against unrelated new nodes too.
func TestGateSkippedEndpointReservationKeepsQuota(t *testing.T) {
	db := r11OpenDB(t)
	r14Config(t, db, "ingress_zero_yield_quota", "1")
	src := r11Source(t, db, 1)
	old := r14SSNode(t, db, src, "8.8.8.8", "old-1")

	feed := []json.RawMessage{
		json.RawMessage(`{"name":"y","type":"ss","server":"1.1.1.1","port":443,"cipher":"aes-128-gcm","password":"CHANGE_ME"}`),
		json.RawMessage(`{"name":"x","type":"unknownproto","server":"8.8.8.8","port":443}`),
	}
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, feed); err != nil {
		t.Fatal(err)
	}
	if got := r14Mappings(t, db, src); got != 1 {
		t.Fatalf("mappings = %d, want 1", got)
	}
	if !r11Mapped(t, db, src, old) {
		t.Fatal("protected old mapping was pruned")
	}
	var yCount int64
	if err := db.Model(&model.Node{}).Where("server = ?", "1.1.1.1").Count(&yCount).Error; err != nil {
		t.Fatal(err)
	}
	if yCount != 0 {
		t.Fatal("unrelated new node spent the protected slot")
	}
}
