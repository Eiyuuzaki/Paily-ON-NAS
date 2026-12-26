package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestCrossInstanceDeadSourceCannotReceiveMappings(t *testing.T) {
	path := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "source-lock.db")) + "?_pragma=busy_timeout(10000)"
	open := func() *gorm.DB {
		db, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Discard})
		if err != nil {
			t.Fatal(err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = sqlDB.Close() })
		return db
	}
	dbA, dbB := open(), open()
	if err := dbA.AutoMigrate(&model.Source{}, &model.Node{}, &model.NodeSource{}, &model.FetchInbox{}, &model.Config{},
		&model.NodeInitialCheck{}, &model.NodeDeepCheck{}, &model.NodeTagScore{}, &model.NodeTimeHealth{}, &model.UrgentCheck{}); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	sourceID := uuid.New()
	if err := dbA.Create(&model.Source{ID: sourceID, Type: "subscribe", Content: "x", Status: "active"}).Error; err != nil {
		t.Fatal(err)
	}

	// Instance A first reads status=active outside any transaction, as
	// UpsertFromFetchResult does before the write loop.
	var pre model.Source
	if err := dbA.Select("status").First(&pre, "id = ?", sourceID).Error; err != nil {
		t.Fatal(err)
	}
	if pre.Status != "active" {
		t.Fatalf("pre-read status = %q", pre.Status)
	}

	uA := NewUpsertService(dbA)
	p1 := parsedNode{hash: "hash-one", protocol: "http", server: "192.0.2.10", port: 443, rawJSON: []byte(`{"type":"http","server":"192.0.2.10","port":443}`)}
	p2 := parsedNode{hash: "hash-two", protocol: "http", server: "192.0.2.11", port: 443, rawJSON: []byte(`{"type":"http","server":"192.0.2.11","port":443}`)}

	// Control: writing while active succeeds and proves the row-lock SQL works.
	if _, err := uA.upsertOne(ctx, sourceID, p1, ""); err != nil {
		t.Fatalf("active upsertOne failed: %v", err)
	}
	if err := dbA.Create(&model.Node{ID: uuid.New(), Hash: "adopted-hash", Server: "192.0.2.12", Port: 443, Protocol: "http", Raw: "{}", CreatedAt: time.Now(), UpdatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}

	// Instance B commits status='dead' and mapping cleanup on its own
	// connection (sourcelock is process-local and not shared here).
	if err := dbB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Source{}).Where("id = ? AND status = ?", sourceID, "active").
			Updates(map[string]any{"status": "dead", "updated_at": time.Now()}).Error; err != nil {
			return err
		}
		return tx.Where("source_id = ?", sourceID).Delete(&model.NodeSource{}).Error
	}); err != nil {
		t.Fatal(err)
	}

	// Instance A now runs write helpers from after its stale pre-check, with
	// no process-local sourcelock held, against a separate DB connection.
	if _, err := uA.upsertOne(ctx, sourceID, p2, ""); !errors.Is(err, errSourceNotActive) {
		t.Fatalf("upsertOne after dead commit = %v, want errSourceNotActive", err)
	}
	if _, err := uA.ensureMappingAfterConflict(ctx, sourceID, "adopted-hash", ""); !errors.Is(err, errSourceNotActive) {
		t.Fatalf("ensureMappingAfterConflict after dead commit = %v, want errSourceNotActive", err)
	}
	if err := uA.UpsertFromFetchResult(ctx, sourceID, uuid.Nil, true, []json.RawMessage{
		[]byte(`{"type":"http","server":"192.0.2.11","port":443}`),
	}); err != nil {
		t.Fatalf("full UpsertFromFetchResult on dead source should no-op cleanly: %v", err)
	}

	var mappingCount int64
	if err := dbA.Model(&model.NodeSource{}).Where("source_id = ?", sourceID).Count(&mappingCount).Error; err != nil {
		t.Fatal(err)
	}
	if mappingCount != 0 {
		t.Fatalf("dead source has %d mappings after cross-instance upsert attempts, want 0", mappingCount)
	}
	var newNodeCount int64
	if err := dbA.Model(&model.Node{}).Where("hash = ?", p2.hash).Count(&newNodeCount).Error; err != nil {
		t.Fatal(err)
	}
	if newNodeCount != 0 {
		t.Fatal("upsertOne inserted a new node for a dead source before aborting")
	}
}
