package migrate

import (
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestSkippedEquivalentSourcesNotInsertedWithoutUniqueIndex(t *testing.T) {
	dstDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "dst.sqlite")),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := dstDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	// Deliberately do not create idx_sources_type_content_hash: only the skipped
	// filter prevents the cross-ID duplicate row from being inserted.
	if err := dstDB.AutoMigrate(&model.Source{}, &model.Config{}, &model.Sponsor{},
		&model.FormatConfig{}, &model.CFAccount{}); err != nil {
		t.Fatal(err)
	}
	if dstDB.Migrator().HasIndex(&model.Source{}, "idx_sources_type_content_hash") {
		t.Fatal("fixture unexpectedly has source unique index")
	}

	existing := model.Source{
		ID: uuid.New(), Type: "subscribe", Content: "https://example.invalid/feed",
		Status: "active", Identifier: "feed-1",
	}
	existing.ContentHash = model.ContentHashFor(existing.Content)
	if err := dstDB.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}

	equivalent := existing
	equivalent.ID = uuid.New()
	fresh := model.Source{
		ID: uuid.New(), Type: "subscribe", Content: "https://example.invalid/other",
		Status: "active",
	}
	fresh.ContentHash = model.ContentHashFor(fresh.Content)
	sources := []model.Source{equivalent, fresh}

	skipped, err := checkConflicts(dstDB, sources, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("checkConflicts: %v", err)
	}
	if len(skipped["sources"]) != 1 || skipped["sources"][0] != equivalent.ID.String() {
		t.Fatalf("skipped sources = %v, want [%s]", skipped["sources"], equivalent.ID)
	}

	idOf := func(s *model.Source) string { return s.ID.String() }
	for run := 1; run <= 2; run++ {
		if err := dstDB.Transaction(func(tx *gorm.DB) error {
			_, err := insertRows(tx, filterSkippedRows(sources, skipped["sources"], idOf))
			return err
		}); err != nil {
			t.Fatalf("run %d insert: %v", run, err)
		}
		var total int64
		if err := dstDB.Model(&model.Source{}).Count(&total).Error; err != nil {
			t.Fatal(err)
		}
		if total != 2 {
			t.Fatalf("run %d: sources count = %d, want 2 (no cross-ID duplicate)", run, total)
		}
	}

	var kept model.Source
	if err := dstDB.Where("content = ?", existing.Content).First(&kept).Error; err != nil {
		t.Fatal(err)
	}
	if kept.ID != existing.ID {
		t.Fatalf("existing target source replaced: got %s want %s", kept.ID, existing.ID)
	}
	var freshCount int64
	if err := dstDB.Model(&model.Source{}).Where("id = ?", fresh.ID).Count(&freshCount).Error; err != nil {
		t.Fatal(err)
	}
	if freshCount != 1 {
		t.Fatalf("non-conflicting fresh source not inserted: count=%d", freshCount)
	}
}

func TestFreshTargetInsertsAllNonSkippedRows(t *testing.T) {
	dstDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "fresh.sqlite")),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := dstDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := dstDB.AutoMigrate(&model.Source{}, &model.Config{}, &model.Sponsor{},
		&model.FormatConfig{}, &model.CFAccount{}); err != nil {
		t.Fatal(err)
	}
	sources := []model.Source{
		{ID: uuid.New(), Type: "node", Content: "a"},
		{ID: uuid.New(), Type: "node", Content: "b"},
	}
	skipped, err := checkConflicts(dstDB, sources, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	n, err := insertRows(dstDB, filterSkippedRows(sources, skipped["sources"],
		func(s *model.Source) string { return s.ID.String() }))
	if err != nil || n != 2 {
		t.Fatalf("fresh target insert = (%d, %v), want (2, nil)", n, err)
	}
}

func TestFilterSkippedRowsSponsorAndAccountIDs(t *testing.T) {
	spID, acID := uuid.New(), uuid.New()
	sponsors := []model.Sponsor{{ID: spID, Name: "keep"}, {ID: uuid.New(), Name: "skip"}}
	keptS := filterSkippedRows(sponsors, []string{sponsors[1].ID.String()},
		func(s *model.Sponsor) string { return s.ID.String() })
	if len(keptS) != 1 || keptS[0].ID != spID {
		t.Fatalf("sponsor filter = %+v", keptS)
	}
	accounts := []model.CFAccount{{ID: acID, Name: "keep"}, {ID: uuid.New(), Name: "skip"}}
	keptA := filterSkippedRows(accounts, []string{accounts[1].ID.String()},
		func(a *model.CFAccount) string { return a.ID.String() })
	if len(keptA) != 1 || keptA[0].ID != acID {
		t.Fatalf("account filter = %+v", keptA)
	}
}
