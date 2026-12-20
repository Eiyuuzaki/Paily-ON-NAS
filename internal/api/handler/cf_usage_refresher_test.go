package handler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestUsageRefreshTickDiscardsDeletedAccountStaging(t *testing.T) {
	t.Setenv("CF_TOKEN_DIR", t.TempDir())

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.CFAccount{}, &model.Config{}); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	id := uuid.New()
	staging := cfTokenStagingPath(id)
	if err := os.MkdirAll(filepath.Dir(staging), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staging, []byte(a33Token), 0o600); err != nil {
		t.Fatal(err)
	}

	usageRefreshTick(context.Background(), db, nil)
	a33AssertAbsent(t, staging)
	a33AssertAbsent(t, cfTokenPath(id))

	usageRefreshTick(context.Background(), db, nil)
	a33AssertAbsent(t, staging)
	a33AssertAbsent(t, cfTokenPath(id))
}
