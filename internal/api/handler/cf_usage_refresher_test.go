package handler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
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

// R10: a fresh reading whose cache write fails must not be published
// from the stale cache entry it failed to replace.
func TestUsageRefreshTickSkipsPublishOnCacheWriteFailure(t *testing.T) {
	db := openCFUsageTestDB(t)
	id := uuid.New()
	testCFUsageID = id
	seedCFUsageAccount(t, db, id, "visible-tag")
	// Stale cache says exhausted; the live reading below says zero.
	putCFUsageCache(t, db, id, `{"account_tag":"visible-tag","total_today":100000,"quota_daily":100000}`)
	t.Setenv("CF_TOKEN_DIR", t.TempDir())
	if err := writeTokenFile(id, "example-token"); err != nil {
		t.Fatal(err)
	}
	// Fail only the usage-cache write; publishing would still succeed,
	// so a published row proves the tick went ahead anyway.
	for _, trigger := range []string{
		`CREATE TRIGGER fail_usage_insert BEFORE INSERT ON configs
		 WHEN NEW.key LIKE 'cf_usage_%'
		 BEGIN SELECT RAISE(ABORT, 'cache write blocked'); END`,
		`CREATE TRIGGER fail_usage_update BEFORE UPDATE ON configs
		 WHEN NEW.key LIKE 'cf_usage_%'
		 BEGIN SELECT RAISE(ABORT, 'cache write blocked'); END`,
	} {
		if err := db.Exec(trigger).Error; err != nil {
			t.Fatal(err)
		}
	}

	server := serveCFUsageAPI(t, db, []string{"visible-tag"}, false)
	oldBase := cfAPIBaseURL
	cfAPIBaseURL = server.URL
	t.Cleanup(func() { cfAPIBaseURL = oldBase })

	counter := &quotaAuditRebuildCounter{}
	usageRefreshTick(context.Background(), db, counter)

	var published int
	if err := db.Raw(`SELECT count(*) FROM configs WHERE key = ?`, cfquota.IDsKey).Scan(&published).Error; err != nil {
		t.Fatal(err)
	}
	if published != 0 {
		t.Fatalf("published exhausted set from stale cache after cache write failure")
	}
	if counter.calls != 0 {
		t.Fatalf("rebuild triggered %d times after skipped publish", counter.calls)
	}
}
