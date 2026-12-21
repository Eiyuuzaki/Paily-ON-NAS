package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// A8: the ingress admission set is decided once per inbox row. A retry
// after the first admitted node was written must not re-roll the
// per-source new-node quota for a second endpoint.
func TestInboxAdmissionPersistsAcrossRetries(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "admission.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Source{}, &model.Node{}, &model.NodeSource{}, &model.FetchInbox{}, &model.Config{}, &model.NodeInitialCheck{}, &model.NodeDeepCheck{}); err != nil {
		t.Fatal(err)
	}
	// Cap brand-new admissions per source at 1.
	if err := db.Create(&model.Config{Key: "ingress_max_new_per_source", Value: "1"}).Error; err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	srcID := uuid.New()
	if err := db.Create(&model.Source{ID: srcID, Type: "subscribe", Content: "x", Status: "active", Priority: 0}).Error; err != nil {
		t.Fatal(err)
	}
	inboxID := uuid.New()
	if err := db.Create(&model.FetchInbox{ID: inboxID, Payload: []byte("{}")}).Error; err != nil {
		t.Fatal(err)
	}

	nodeA := json.RawMessage(`{"name":"a","type":"http","server":"8.8.8.8","port":443,"username":"u1","password":"p1"}`)
	nodeB := json.RawMessage(`{"name":"b","type":"http","server":"8.8.4.4","port":443,"username":"u2","password":"p2"}`)
	u := NewUpsertService(db)

	// First attempt: only A admitted (cap 1).
	if err := u.UpsertFromFetchResult(ctx, srcID, inboxID, true, []json.RawMessage{nodeA, nodeB}); err != nil {
		t.Fatal(err)
	}
	var mappings int64
	if err := db.Model(&model.NodeSource{}).Where("source_id = ?", srcID).Count(&mappings).Error; err != nil {
		t.Fatal(err)
	}
	if mappings != 1 {
		t.Fatalf("mappings after first attempt = %d, want 1", mappings)
	}

	// Retry of the same inbox row: A is now existing, but the persisted
	// admission set must keep B out.
	if err := u.UpsertFromFetchResult(ctx, srcID, inboxID, true, []json.RawMessage{nodeA, nodeB}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.NodeSource{}).Where("source_id = ?", srcID).Count(&mappings).Error; err != nil {
		t.Fatal(err)
	}
	if mappings != 1 {
		t.Fatalf("mappings after retry = %d, want still 1 (quota re-rolled)", mappings)
	}

	// A new inbox row is a new round and may admit B.
	inbox2 := uuid.New()
	if err := db.Create(&model.FetchInbox{ID: inbox2, Payload: []byte("{}")}).Error; err != nil {
		t.Fatal(err)
	}
	if err := u.UpsertFromFetchResult(ctx, srcID, inbox2, true, []json.RawMessage{nodeA, nodeB}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.NodeSource{}).Where("source_id = ?", srcID).Count(&mappings).Error; err != nil {
		t.Fatal(err)
	}
	if mappings != 2 {
		t.Fatalf("mappings after new round = %d, want 2", mappings)
	}
}
