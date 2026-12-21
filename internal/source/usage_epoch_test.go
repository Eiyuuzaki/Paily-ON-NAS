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

// A5: switching a source's subscription content resets the usage
// baseline; the new subscription's first report re-baselines without
// booking its cumulative counters, later reports book only deltas,
// and a late report captured under the old content is ignored.
func TestUsageEpochSwitchRebaselinesWithoutBooking(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "epoch.db")), &gorm.Config{Logger: logger.Discard})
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
	contentA := "https://a.example.com/sub"
	hashA := model.ContentHashFor(contentA)
	src := model.Source{
		ID: id, Type: "subscribe", Content: contentA, ContentHash: hashA,
		Status: "active", Upload: 900, Download: 0, Total: 1000, Expire: 2000000000,
		UsageEpoch: hashA,
	}
	if err := db.Create(&src).Error; err != nil {
		t.Fatal(err)
	}

	// Switch to subscription B.
	contentB := "https://b.example.com/sub"
	hashB := model.ContentHashFor(contentB)
	if _, err := service.Update(ctx, id, nil, nil, &contentB, nil); err != nil {
		t.Fatal(err)
	}
	var got model.Source
	if err := db.First(&got, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Upload != 0 || got.Total != 0 || got.Expire != 0 || got.UsageEpoch != "" {
		t.Fatalf("baseline not reset on switch: %+v", got)
	}

	// B's first report: baseline only, no ledger booking.
	if err := service.UpdateUsage(ctx, id, hashB, 10, 0, 500, 1900000000); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&got, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Upload != 10 || got.Total != 500 || got.UsageEpoch != hashB {
		t.Fatalf("first B report baseline wrong: %+v", got)
	}
	var dailyCount int64
	if err := db.Model(&model.SourceTrafficDaily{}).Where("source_id = ?", id).Count(&dailyCount).Error; err != nil {
		t.Fatal(err)
	}
	if dailyCount != 0 {
		t.Fatalf("first B report booked %d ledger rows, want 0", dailyCount)
	}

	// B's second report books only the delta.
	if err := service.UpdateUsage(ctx, id, hashB, 15, 0, 500, 1900000000); err != nil {
		t.Fatal(err)
	}
	var daily model.SourceTrafficDaily
	if err := db.Where("source_id = ?", id).First(&daily).Error; err != nil {
		t.Fatal(err)
	}
	if daily.Upload != 5 {
		t.Fatalf("ledger upload = %d, want delta 5", daily.Upload)
	}

	// A late report captured under content A must not touch B's baseline.
	if err := service.UpdateUsage(ctx, id, hashA, 950, 0, 1000, 2000000000); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&got, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Upload != 15 || got.Total != 500 {
		t.Fatalf("late A report polluted B baseline: %+v", got)
	}

	// Editing only the info text must not reset the baseline.
	info := "renamed"
	if _, err := service.Update(ctx, id, nil, &info, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&got, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Upload != 15 || got.UsageEpoch != hashB {
		t.Fatalf("info-only edit reset baseline: %+v", got)
	}
}

// Rows predating usage_epoch carry an empty epoch with counters already
// accumulated under the current content hash: their first post-upgrade
// report books its delta. A row whose counters were all zeroed by a
// content switch still re-baselines without booking.
func TestUsageEpochLegacyRowBooksDelta(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "legacy-epoch.db")), &gorm.Config{Logger: logger.Discard})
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
	hashA := model.ContentHashFor("https://a.example.com/sub")

	legacy := model.Source{
		ID: uuid.New(), Type: "subscribe", Content: "https://a.example.com/sub", ContentHash: hashA,
		Status: "active", Upload: 100, Download: 0, Total: 1000, Expire: 2000000000,
		UsageEpoch: "",
	}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.UpdateUsage(ctx, legacy.ID, hashA, 110, 0, 1000, 2000000000); err != nil {
		t.Fatal(err)
	}
	var daily model.SourceTrafficDaily
	if err := db.Where("source_id = ?", legacy.ID).First(&daily).Error; err != nil {
		t.Fatal(err)
	}
	if daily.Upload != 10 {
		t.Fatalf("legacy ledger upload = %d, want delta 10", daily.Upload)
	}
	var got model.Source
	if err := db.First(&got, "id = ?", legacy.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Upload != 110 || got.UsageEpoch != hashA {
		t.Fatalf("legacy row after report: %+v", got)
	}

	switched := model.Source{
		ID: uuid.New(), Type: "subscribe", Content: "https://a.example.com/sub", ContentHash: hashA,
		Status: "active", Upload: 0, Download: 0, Total: 0, Expire: 0,
		UsageEpoch: "",
	}
	if err := db.Create(&switched).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.UpdateUsage(ctx, switched.ID, hashA, 50, 0, 1000, 2000000000); err != nil {
		t.Fatal(err)
	}
	var dailyCount int64
	if err := db.Model(&model.SourceTrafficDaily{}).Where("source_id = ?", switched.ID).Count(&dailyCount).Error; err != nil {
		t.Fatal(err)
	}
	if dailyCount != 0 {
		t.Fatalf("switched row booked %d ledger rows, want 0", dailyCount)
	}
	var gotSwitched model.Source
	if err := db.First(&gotSwitched, "id = ?", switched.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotSwitched.Upload != 50 || gotSwitched.UsageEpoch != hashA {
		t.Fatalf("switched row after report: %+v", gotSwitched)
	}
}
