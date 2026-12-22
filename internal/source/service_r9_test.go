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

// R9-02: reapplying the already-current content must not clear the usage
// baseline established after the switch.
func TestUpdateSameContentDoesNotResetEstablishedUsageBaseline(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "r9.db")), &gorm.Config{Logger: logger.Discard})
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
	svc := NewService(db, NoopCleanup{})
	id := uuid.New()
	contentA := "https://a.example.com/sub"
	src := model.Source{
		ID: id, Type: "subscribe", Content: contentA,
		ContentHash: model.ContentHashFor(contentA), Status: "active",
	}
	if err := db.Create(&src).Error; err != nil {
		t.Fatal(err)
	}

	contentB := "https://b.example.com/sub"
	if _, err := svc.Update(ctx, id, nil, nil, &contentB, nil); err != nil {
		t.Fatal(err)
	}
	hashB := model.ContentHashFor(contentB)
	if err := svc.UpdateUsage(ctx, id, hashB, 100, 200, 300, 400); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, id, nil, nil, &contentB, nil); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.ContentHash != hashB || got.UsageEpoch != hashB {
		t.Fatalf("content epoch changed: hash=%q usage_epoch=%q, want %q", got.ContentHash, got.UsageEpoch, hashB)
	}
	if got.Upload != 100 || got.Download != 200 || got.Total != 300 || got.Expire != 400 {
		t.Fatalf("usage baseline was reset: upload=%d download=%d total=%d expire=%d",
			got.Upload, got.Download, got.Total, got.Expire)
	}
}
