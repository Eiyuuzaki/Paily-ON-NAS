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

func TestMarkFetchDeadAndCleanDeletedSource(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "deleted_source.sqlite")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Source{}, &model.SourceFetchHistory{}, &model.Config{}); err != nil {
		t.Fatal(err)
	}
	// C-M2: nil cleanup would panic if called; an already-deleted source must
	// return before attempting to remove any mappings.
	s := &Service{db: db}
	changed, err := s.MarkFetchDeadAndClean(context.Background(), uuid.New())
	if err != nil || changed {
		t.Fatalf("MarkFetchDeadAndClean = (%v, %v), want (false, nil)", changed, err)
	}
}
