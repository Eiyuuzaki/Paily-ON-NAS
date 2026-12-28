package fetcher

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"gorm.io/gorm"
)

// F01: a late fetch result captured under a superseded subscription (hash
// A) must not delete the current subscription's (hash B) mappings, write
// history, or flip the source dead. B's own results still apply.
func f01Setup(t *testing.T) (*gorm.DB, *Handler, uuid.UUID, uuid.UUID) {
	t.Helper()
	db := r10FetcherDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.NodeSource{}, &model.SourceFetchHistory{},
		&model.Config{}, &model.NodeInitialCheck{}, &model.NodeDeepCheck{},
		&model.NodeTagScore{}, &model.NodeTimeHealth{}, &model.UrgentCheck{}); err != nil {
		t.Fatal(err)
	}
	srcID := uuid.New()
	if err := db.Create(&model.Source{
		ID: srcID, Type: "subscribe", Content: "https://b.example.invalid/sub",
		ContentHash: "hash-b", Status: "active", Priority: 1,
		CreatedAt: time.Now().Add(-30 * 24 * time.Hour),
	}).Error; err != nil {
		t.Fatal(err)
	}
	nodeID := uuid.New()
	if err := db.Create(&model.Node{
		ID: nodeID, Hash: "node-b", Server: "8.8.8.8", Port: 443,
		Protocol: "http", Raw: `{}`, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeSource{NodeID: nodeID, SourceID: srcID, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	svc := source.NewService(db, node.NewService(db))
	h := NewHandler(svc, node.NewUpsertService(db), nil, nil, db)
	return db, h, srcID, nodeID
}

func f01Inbox(t *testing.T, db *gorm.DB, srcID uuid.UUID, hash string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if err := db.Create(&model.FetchInbox{
		ID: id, CreatedAt: time.Now(), SourceID: &srcID, Payload: []byte(`{}`),
		ContentHash: hash, NextAttemptAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	return id
}

func f01Counts(t *testing.T, db *gorm.DB, srcID uuid.UUID) (mappings, histories int64, status string) {
	t.Helper()
	if err := db.Model(&model.NodeSource{}).Where("source_id = ?", srcID).Count(&mappings).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.SourceFetchHistory{}).Where("source_id = ?", srcID).Count(&histories).Error; err != nil {
		t.Fatal(err)
	}
	var src model.Source
	if err := db.Select("status").Where("id = ?", srcID).First(&src).Error; err != nil {
		t.Fatal(err)
	}
	return mappings, histories, src.Status
}

func TestProcessOneStaleEmptySnapshotSkipped(t *testing.T) {
	db, h, srcID, _ := f01Setup(t)
	// Two B results already applied (history), then A's late empty success.
	for i := 0; i < 2; i++ {
		if err := db.Create(&model.SourceFetchHistory{
			SourceID: srcID, Success: true, NodeCount: 1, FetchedAt: time.Now(),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	inboxID := f01Inbox(t, db, srcID, "hash-a")
	zero := 0
	result := api.FetchResult{
		SourceId: openapi_types.UUID(srcID), Success: true, NodeCount: &zero,
	}
	if err := h.processOne(context.Background(), inboxID, "", result); err != nil {
		t.Fatal(err)
	}
	mappings, histories, status := f01Counts(t, db, srcID)
	if mappings != 1 || histories != 2 || status != "active" {
		t.Fatalf("mappings=%d histories=%d status=%s, want 1/2/active", mappings, histories, status)
	}
	var nodeCount int64
	if err := db.Model(&model.Node{}).Count(&nodeCount).Error; err != nil {
		t.Fatal(err)
	}
	if nodeCount != 1 {
		t.Fatalf("nodes = %d, want 1 (orphan not physically deleted)", nodeCount)
	}
}

func TestProcessOneStaleNonEmptyAndFailureSkipped(t *testing.T) {
	db, h, srcID, _ := f01Setup(t)
	nodes := []map[string]interface{}{
		{"type": "http", "server": "1.1.1.1", "port": float64(443), "username": "a", "password": "CHANGE_ME"},
	}
	one := 1
	stale := api.FetchResult{
		SourceId: openapi_types.UUID(srcID), Success: true, NodeCount: &one, Nodes: &nodes,
	}
	if err := h.processOne(context.Background(), f01Inbox(t, db, srcID, "hash-a"), "", stale); err != nil {
		t.Fatal(err)
	}
	failure := api.FetchResult{SourceId: openapi_types.UUID(srcID), Success: false, NodeCount: &one}
	if err := h.processOne(context.Background(), f01Inbox(t, db, srcID, "hash-a"), "", failure); err != nil {
		t.Fatal(err)
	}
	mappings, histories, status := f01Counts(t, db, srcID)
	if mappings != 1 || histories != 0 || status != "active" {
		t.Fatalf("mappings=%d histories=%d status=%s, want 1/0/active", mappings, histories, status)
	}
	var added int64
	if err := db.Model(&model.Node{}).Where("server = ?", "1.1.1.1").Count(&added).Error; err != nil {
		t.Fatal(err)
	}
	if added != 0 {
		t.Fatal("stale snapshot node was ingested")
	}
}

func TestProcessOneCurrentVersionStillApplies(t *testing.T) {
	db, h, srcID, _ := f01Setup(t)
	zero := 0
	result := api.FetchResult{
		SourceId: openapi_types.UUID(srcID), Success: true, NodeCount: &zero,
	}
	if err := h.processOne(context.Background(), f01Inbox(t, db, srcID, "hash-b"), "", result); err != nil {
		t.Fatal(err)
	}
	mappings, histories, _ := f01Counts(t, db, srcID)
	if mappings != 0 || histories != 1 {
		t.Fatalf("mappings=%d histories=%d, want 0/1 (B empty snapshot clears)", mappings, histories)
	}
}

// switchDuringUpsert simulates the source switching subscription while a
// result is being processed: the dead verdict afterwards belongs to the
// old version and must be skipped even when the source looks fetch-dead.
type switchDuringUpsert struct {
	db    *gorm.DB
	srcID uuid.UUID
}

func (s switchDuringUpsert) UpsertFromFetchResultVersioned(_ context.Context, _, _ uuid.UUID, _ bool, _ []json.RawMessage, _ string) error {
	return s.db.Model(&model.Source{}).Where("id = ?", s.srcID).
		Update("content_hash", "hash-c").Error
}

func TestProcessOneSwitchMidProcessingSkipsDeadVerdict(t *testing.T) {
	db, h, srcID, _ := f01Setup(t)
	// Fetch-dead Path A: history covers the window and every fetch in it
	// failed, so the verdict at evaluation time is dead.
	for _, at := range []time.Time{
		time.Now().Add(-30 * 24 * time.Hour),
		time.Now().Add(-24 * time.Hour),
	} {
		if err := db.Create(&model.SourceFetchHistory{
			SourceID: srcID, Success: false, NodeCount: 0, FetchedAt: at,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	h.upsertPort = switchDuringUpsert{db: db, srcID: srcID}
	zero := 0
	result := api.FetchResult{
		SourceId: openapi_types.UUID(srcID), Success: false, NodeCount: &zero,
	}
	if err := h.processOne(context.Background(), f01Inbox(t, db, srcID, "hash-b"), "", result); err != nil {
		t.Fatal(err)
	}
	_, _, status := f01Counts(t, db, srcID)
	if status != "active" {
		t.Fatalf("status = %s, want active (dead verdict was for superseded version)", status)
	}
}
