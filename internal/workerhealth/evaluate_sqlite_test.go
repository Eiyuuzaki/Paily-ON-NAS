package workerhealth

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R3-01/S05-03/B05-01: EvaluateRun must run on SQLite (no bool_or,
// percentile_disc, ~ regex or paily_safe_jsonb), fold SNI case into one
// Worker identity, and count a 0ms measurement as valid.
func TestEvaluateRunSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "wh.sqlite")),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sql db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.NodeDeepCheck{}, &model.Source{},
		&model.NodeSource{}, &model.WorkerHealth{}, &model.WorkerHealthHistory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	runID := uuid.New()
	now := time.Now()
	src := model.Source{ID: uuid.New(), Type: "node", Content: "x", Origin: "self-built"}
	if err := db.Create(&src).Error; err != nil {
		t.Fatalf("source: %v", err)
	}
	mk := func(sni string, lat int) {
		id := uuid.New()
		raw := fmt.Sprintf(`{"servername":%q}`, sni)
		node := model.Node{ID: id, Hash: fmt.Sprintf("h-%s", id), Server: "192.0.2.1",
			Protocol: "vless", Raw: raw}
		if err := db.Create(&node).Error; err != nil {
			t.Fatalf("node: %v", err)
		}
		if err := db.Create(&model.NodeSource{NodeID: id, SourceID: src.ID}).Error; err != nil {
			t.Fatalf("link: %v", err)
		}
		chk := model.NodeDeepCheck{NodeID: id, CheckRunID: runID, AvgLatencyMs: lat,
			Source: "direct", CheckedAt: now}
		if err := db.Create(&chk).Error; err != nil {
			t.Fatalf("check: %v", err)
		}
	}
	mk("Relay.Example.COM", 0)
	mk("relay.example.com", 120)

	if err := EvaluateRun(context.Background(), db, runID.String()); err != nil {
		t.Fatalf("EvaluateRun: %v", err)
	}
	var rows []model.WorkerHealth
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("read worker_health: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("worker_health rows = %d, want 1 (case-folded identity)", len(rows))
	}
	if rows[0].WorkerID != "relay.example.com" {
		t.Fatalf("worker_id = %q, want relay.example.com", rows[0].WorkerID)
	}
}
