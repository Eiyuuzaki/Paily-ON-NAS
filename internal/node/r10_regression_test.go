package node

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R10-3: a dead-lettered run carries finished_at but never completed
// processing; the CheckerTag filter must fall back to the latest run
// that actually completed (legacy runs without a work row included).
func TestListCheckerTagSkipsDeadLetteredRun(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "node.sqlite")),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.NodeInitialCheck{},
		&model.CheckerRun{}, &model.CheckWork{}); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	goodNode, deadNode := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{goodNode, deadNode} {
		if err := db.Create(&model.Node{
			ID: id, Hash: "h-" + id.String(), Server: "192.0.2.1",
			Protocol: "vless", Raw: "{}", Alive: true,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	legacyRun, deadRun := uuid.New(), uuid.New()
	// Legacy completed run (no work row) with goodNode alive.
	if err := db.Create(&model.CheckerRun{
		ID: legacyRun, CheckerTag: "tag-a", NodeCount: 1,
		CompletedAt: now.Add(-time.Hour),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeInitialCheck{
		NodeID: goodNode, CheckRunID: legacyRun, CheckerTag: "tag-a",
		LatencyMs: 50, CheckedAt: now.Add(-time.Hour),
	}).Error; err != nil {
		t.Fatal(err)
	}
	// Newer dead-lettered run with deadNode alive: finished_at is set,
	// but the round never completed.
	if err := db.Create(&model.CheckerRun{
		ID: deadRun, CheckerTag: "tag-a", NodeCount: 1, CompletedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.CheckWork{
		RunID: deadRun, CreatedAt: now, FinishedAt: &now, DeadLetteredAt: &now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeInitialCheck{
		NodeID: deadNode, CheckRunID: deadRun, CheckerTag: "tag-a",
		LatencyMs: 50, CheckedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}

	tag := "tag-a"
	nodes, total, err := NewService(db).List(context.Background(),
		NodeListFilter{CheckerTag: &tag, Page: 1, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(nodes) != 1 || nodes[0].ID != goodNode {
		t.Fatalf("CheckerTag list = total %d nodes %+v, want only the legacy run's node", total, nodes)
	}
}
