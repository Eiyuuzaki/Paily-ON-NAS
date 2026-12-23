package checker

import (
	"context"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestUpdateProbeClocksSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	statements := []string{
		"CREATE TABLE nodes (id TEXT PRIMARY KEY, last_probe_at DATETIME, last_direct_check_at DATETIME)",
		"CREATE TABLE node_initial_checks (node_id TEXT, checked_at DATETIME, check_run_id TEXT)",
		"CREATE TABLE node_deep_checks (node_id TEXT, checked_at DATETIME, check_run_id TEXT, source TEXT)",
	}
	for _, stmt := range statements {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("create schema: %v", err)
		}
	}

	nodeID := uuid.New()
	runID := uuid.New()
	checkedAt := time.Now().UTC()
	if err := db.Exec(
		"INSERT INTO nodes (id, last_probe_at, last_direct_check_at) VALUES (?, NULL, NULL)",
		nodeID.String(),
	).Error; err != nil {
		t.Fatalf("insert node: %v", err)
	}
	if err := db.Exec(
		"INSERT INTO node_initial_checks (node_id, checked_at, check_run_id) VALUES (?, ?, ?)",
		nodeID.String(), checkedAt, runID.String(),
	).Error; err != nil {
		t.Fatalf("insert initial check: %v", err)
	}
	if err := db.Exec(
		"INSERT INTO node_deep_checks (node_id, checked_at, check_run_id, source) VALUES (?, ?, ?, 'direct')",
		nodeID.String(), checkedAt, runID.String(),
	).Error; err != nil {
		t.Fatalf("insert deep check: %v", err)
	}

	if err := (&Handler{db: db}).updateProbeClocks(context.Background(), runID, true, true); err != nil {
		t.Fatalf("update probe clocks: %v", err)
	}
	var count int64
	if err := db.Raw(
		"SELECT COUNT(*) FROM nodes WHERE last_probe_at IS NOT NULL AND last_direct_check_at IS NOT NULL",
	).Scan(&count).Error; err != nil {
		t.Fatalf("count updated nodes: %v", err)
	}
	if count != 1 {
		t.Fatalf("updated rows = %d, want 1", count)
	}
}
