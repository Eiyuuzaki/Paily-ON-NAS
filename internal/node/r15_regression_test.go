package node

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

// R15/C-01: retained sole-source occupancy must be restored before feed order
// allows a new node to consume an endpoint slot.
func TestGateRetainedEndpointOccupancyPreScanned(t *testing.T) {
	db := r11OpenDB(t)
	r14Config(t, db, "ingress_max_per_endpoint", "1")
	src := r11Source(t, db, 1)
	existing := r11Node(t, db, src, "8.8.8.8", 443, "shared-user")

	feed := []json.RawMessage{
		json.RawMessage(`{"name":"n","type":"http","server":"8.8.8.8","port":443,"username":"new-user","password":"p-new-user"}`),
		json.RawMessage(`{"name":"a","type":"http","server":"8.8.8.8","port":443,"username":"shared-user","password":"p-shared-user"}`),
	}
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, feed); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&model.Node{}).Where("server = ? AND port = ?", "8.8.8.8", 443).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("nodes at endpoint = %d, want 1", count)
	}
	if !r11Mapped(t, db, src, existing) {
		t.Fatal("retained node mapping was not kept")
	}
}

// R15/C-01: retained sole-source protocol occupancy must also be restored
// before a new zero-yield node is considered.
func TestGateRetainedProtocolOccupancyPreScanned(t *testing.T) {
	db := r11OpenDB(t)
	r14Config(t, db, "ingress_zero_yield_quota", "1")
	src := r11Source(t, db, 1)
	existing := r14SSNode(t, db, src, "8.8.8.8", "old-1")

	feed := []json.RawMessage{
		json.RawMessage(`{"name":"n","type":"ss","server":"1.1.1.1","port":443,"cipher":"aes-128-gcm","password":"new-1"}`),
		json.RawMessage(`{"name":"a","type":"ss","server":"8.8.8.8","port":443,"cipher":"aes-128-gcm","password":"old-1"}`),
	}
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, feed); err != nil {
		t.Fatal(err)
	}
	if got := r14Mappings(t, db, src); got != 1 {
		t.Fatalf("mappings = %d, want 1", got)
	}
	var newCount int64
	if err := db.Model(&model.Node{}).Where("server = ?", "1.1.1.1").Count(&newCount).Error; err != nil {
		t.Fatal(err)
	}
	if newCount != 0 {
		t.Fatal("new zero-yield node was admitted")
	}
	if !r11Mapped(t, db, src, existing) {
		t.Fatal("retained node mapping was not kept")
	}
}

// R15/C-08: admission decisions made with a legacy node hash revision must
// be recomputed.
func TestLoadAdmissionRejectsLegacyHashVersion(t *testing.T) {
	db := r11OpenDB(t)
	inboxID := uuid.New()
	if err := db.Create(&model.FetchInbox{ID: inboxID, Payload: []byte("{}")}).Error; err != nil {
		t.Fatal(err)
	}
	legacy := `{"admitted":["stale-old-hash"]}`
	if err := db.Model(&model.FetchInbox{}).Where("id = ?", inboxID).Update("admission_json", legacy).Error; err != nil {
		t.Fatal(err)
	}
	if _, decided, err := NewUpsertService(db).loadAdmission(context.Background(), inboxID); err != nil {
		t.Fatal(err)
	} else if decided {
		t.Fatal("legacy admission decision was treated as current")
	}

	current := `{"version":1,"admitted":["current-hash"]}`
	if err := db.Model(&model.FetchInbox{}).Where("id = ?", inboxID).Update("admission_json", current).Error; err != nil {
		t.Fatal(err)
	}
	admitted, decided, err := NewUpsertService(db).loadAdmission(context.Background(), inboxID)
	if err != nil {
		t.Fatal(err)
	}
	if !decided {
		t.Fatal("current admission decision was not accepted")
	}
	if _, ok := admitted["current-hash"]; !ok {
		t.Fatal("current admission hash was not loaded")
	}
}
