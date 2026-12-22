package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R11/A13: 0.0.0.0/8 is unroutable, not just 0.0.0.0 itself.
func TestIsUnroutableServerZeroNetwork(t *testing.T) {
	for _, s := range []string{"0.1.2.3", "0.255.255.255", "::ffff:0.1.2.3"} {
		if !IsUnroutableServer(s) {
			t.Errorf("%s should be unroutable", s)
		}
	}
	if IsUnroutableServer("8.8.8.8") {
		t.Error("8.8.8.8 should be routable")
	}
}

func r11OpenDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "r11.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Source{}, &model.Node{}, &model.NodeSource{}, &model.FetchInbox{}, &model.Config{},
		&model.NodeInitialCheck{}, &model.NodeDeepCheck{}, &model.NodeTagScore{}, &model.NodeTimeHealth{}, &model.UrgentCheck{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func r11Source(t *testing.T, db *gorm.DB, priority int) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if err := db.Create(&model.Source{ID: id, Type: "subscribe", Content: "x", Status: "active", Priority: priority}).Error; err != nil {
		t.Fatal(err)
	}
	return id
}

func r11Node(t *testing.T, db *gorm.DB, sourceID uuid.UUID, server string, port int, user string) uuid.UUID {
	t.Helper()
	fields := map[string]any{"type": "http", "server": server, "port": float64(port), "username": user, "password": "p-" + user}
	raw, _ := json.Marshal(fields)
	n := &model.Node{
		ID: uuid.New(), Hash: nodeHash(fields), Server: server, Port: port,
		Protocol: "http", Raw: string(raw), CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if n.Hash == "" {
		t.Fatal("empty hash for fixture node")
	}
	if err := db.Create(n).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeSource{NodeID: n.ID, SourceID: sourceID, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	return n.ID
}

func r11Mapped(t *testing.T, db *gorm.DB, sourceID, nodeID uuid.UUID) bool {
	t.Helper()
	var count int64
	if err := db.Model(&model.NodeSource{}).Where("source_id = ? AND node_id = ?", sourceID, nodeID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count > 0
}

// R11/A4: a gate-rejected replacement must not prune the old mapping at the
// same endpoint. The endpoint is saturated by another source's node
// (cap 1), so the rotated-credential replacement is rejected; an admitted
// node elsewhere makes the snapshot partial, which used to prune the old
// mapping and orphan its history.
func TestGateRejectedReplacementProtectsOldMapping(t *testing.T) {
	db := r11OpenDB(t)
	if err := db.Create(&model.Config{Key: "ingress_max_per_endpoint", Value: "1"}).Error; err != nil {
		t.Fatal(err)
	}
	src := r11Source(t, db, 1)
	other := r11Source(t, db, 1)
	oldID := r11Node(t, db, src, "8.8.8.8", 443, "old-user")
	r11Node(t, db, other, "8.8.8.8", 443, "other-user") // saturates the endpoint

	replacement := json.RawMessage(`{"name":"r","type":"http","server":"8.8.8.8","port":443,"username":"new-user","password":"p-new"}`)
	elsewhere := json.RawMessage(`{"name":"e","type":"http","server":"8.8.4.4","port":443,"username":"else-user","password":"p-else"}`)
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true,
		[]json.RawMessage{replacement, elsewhere}); err != nil {
		t.Fatal(err)
	}
	if !r11Mapped(t, db, src, oldID) {
		t.Fatal("old mapping pruned although its replacement was gate-rejected")
	}
}

// R11/A12: an admitted existing hash consumes an endpoint slot, so a new
// hash at the same endpoint is capped out instead of blowing past
// ingress_max_per_endpoint.
func TestExistingHashCountsEndpointSlot(t *testing.T) {
	db := r11OpenDB(t)
	if err := db.Create(&model.Config{Key: "ingress_max_per_endpoint", Value: "1"}).Error; err != nil {
		t.Fatal(err)
	}
	src := r11Source(t, db, 1)
	existingID := r11Node(t, db, src, "8.8.8.8", 443, "old-user")

	same := json.RawMessage(`{"name":"a","type":"http","server":"8.8.8.8","port":443,"username":"old-user","password":"p-old-user"}`)
	newSameEndpoint := json.RawMessage(`{"name":"b","type":"http","server":"8.8.8.8","port":443,"username":"new-user","password":"p-new"}`)
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true,
		[]json.RawMessage{same, newSameEndpoint}); err != nil {
		t.Fatal(err)
	}
	if !r11Mapped(t, db, src, existingID) {
		t.Fatal("existing mapping lost")
	}
	var mappings int64
	if err := db.Model(&model.NodeSource{}).Where("source_id = ?", src).Count(&mappings).Error; err != nil {
		t.Fatal(err)
	}
	if mappings != 1 {
		t.Fatalf("mappings = %d, want 1 (new hash at saturated endpoint must be rejected)", mappings)
	}
}
