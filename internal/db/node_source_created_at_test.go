package db

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestEnsureNodeSourceCreatedAt(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "node_sources.sqlite")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.NodeSource{}); err != nil {
		t.Fatal(err)
	}
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New(), uuid.New()}
	sourceID := uuid.New()
	valid := time.Unix(3600, 0).UTC()
	values := []any{nil, time.Time{}, time.Unix(0, 0).UTC(), valid}
	for i, id := range ids {
		if err := db.Exec(`INSERT INTO node_sources (node_id, source_id, created_at) VALUES (?, ?, ?)`, id, sourceID, values[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	before := time.Now()
	if err := ensureNodeSourceCreatedAt(db); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	var changed int64
	if err := db.Raw(`SELECT changes()`).Scan(&changed).Error; err != nil {
		t.Fatal(err)
	}
	if changed != 3 {
		t.Fatalf("updated %d rows, want 3", changed)
	}
	var rows []model.NodeSource
	if err := db.Order("node_id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(ids) {
		t.Fatalf("got %d rows, want %d", len(rows), len(ids))
	}
	for _, row := range rows {
		if row.NodeID == ids[3] {
			if !row.CreatedAt.Equal(valid) {
				t.Fatalf("valid association time changed: %v", row.CreatedAt)
			}
			continue
		}
		if row.CreatedAt.IsZero() || row.CreatedAt.Before(before) || row.CreatedAt.After(after) {
			t.Fatalf("backfilled time %v outside [%v, %v]", row.CreatedAt, before, after)
		}
	}
	if err := ensureNodeSourceCreatedAt(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT changes()`).Scan(&changed).Error; err != nil {
		t.Fatal(err)
	}
	if changed != 0 {
		t.Fatalf("second run updated %d rows, want 0", changed)
	}
}
