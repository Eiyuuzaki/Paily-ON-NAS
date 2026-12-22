package source

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R10-7: first report establishes a zero baseline (total unknown),
// second report's 100 is a real delta and must reach the daily ledger.
func TestUpdateUsageZeroBaselineThenDeltaBooks(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "usage.sqlite")),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Source{}, &model.SourceTrafficDaily{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	service := NewService(db, NoopCleanup{})
	id := uuid.New()
	content := "https://example.invalid/sub"
	hash := model.ContentHashFor(content)
	if err := db.Create(&model.Source{
		ID: id, Type: "subscribe", Content: content, ContentHash: hash,
		Status: "active",
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := service.UpdateUsage(ctx, id, hash, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	var dailyCount int64
	if err := db.Model(&model.SourceTrafficDaily{}).Count(&dailyCount).Error; err != nil {
		t.Fatal(err)
	}
	if dailyCount != 0 {
		t.Fatalf("baseline report booked %d ledger rows, want 0", dailyCount)
	}

	if err := service.UpdateUsage(ctx, id, hash, 100, 50, 0, 0); err != nil {
		t.Fatal(err)
	}
	var daily model.SourceTrafficDaily
	if err := db.Where("source_id = ?", id).First(&daily).Error; err != nil {
		t.Fatalf("delta after zero baseline not booked: %v", err)
	}
	if daily.Upload != 100 || daily.Download != 50 {
		t.Fatalf("ledger = %d/%d, want 100/50", daily.Upload, daily.Download)
	}
}
