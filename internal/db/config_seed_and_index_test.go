package db

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestSeedConfigsEmitsOnConflictDoNothingSQL(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{
		SQL:   `INSERT INTO "configs"`,
		Write: true,
		Check: func(query string) {
			if !strings.Contains(query, "ON CONFLICT") || !strings.Contains(query, "DO NOTHING") {
				t.Errorf("seed SQL missing ON CONFLICT DO NOTHING: %s", query)
			}
		},
	})
	if err := seedConfigs(db); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateRenamedConfigsConflictSafeSQL(t *testing.T) {
	var steps []dbtest.Step
	steps = append(steps, dbtest.Step{SQL: "BEGIN", Write: true})
	for i := 0; i < len(renamedConfigs); i++ {
		steps = append(steps,
			dbtest.Step{SQL: `FROM "configs"`, Columns: "key value", Rows: []dbtest.Row{{"retired-key", "42"}}},
			dbtest.Step{
				SQL:   `INSERT INTO "configs"`,
				Write: true,
				Check: func(query string) {
					if !strings.Contains(query, "ON CONFLICT") || !strings.Contains(query, "DO NOTHING") {
						t.Errorf("rename insert missing ON CONFLICT DO NOTHING: %s", query)
					}
				},
			},
			dbtest.Step{SQL: `DELETE FROM "configs"`, Write: true},
		)
	}
	steps = append(steps, dbtest.Step{SQL: "COMMIT", Write: true})
	db := dbtest.Open(t, steps...)
	if err := migrateRenamedConfigs(db); err != nil {
		t.Fatal(err)
	}
}

func openSQLiteConfigsDB(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Config{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestSeedConfigsConcurrentSQLiteAndPreservesValues(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "seed.sqlite")) +
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"
	db := openSQLiteConfigsDB(t, dsn)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(8)

	const workers = 8
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- seedConfigs(db)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent seedConfigs failed: %v", err)
		}
	}

	var count int64
	if err := db.Model(&model.Config{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != int64(len(model.DefaultConfigs)) {
		t.Fatalf("seeded config count = %d, want %d", count, len(model.DefaultConfigs))
	}
	var customKey string
	for key := range model.DefaultConfigs {
		customKey = key
		break
	}
	if err := db.Model(&model.Config{}).Where("key = ?", customKey).Update("value", "operator-tuned").Error; err != nil {
		t.Fatal(err)
	}
	if err := seedConfigs(db); err != nil {
		t.Fatal(err)
	}
	var got model.Config
	if err := db.Where("key = ?", customKey).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Value != "operator-tuned" {
		t.Fatalf("seed overwrote existing value: got %q", got.Value)
	}
}

func TestMigrateRenamedConfigsSQLiteKeepsExistingNewValue(t *testing.T) {
	db := openSQLiteConfigsDB(t, filepath.Join(t.TempDir(), "rename.sqlite"))
	if err := db.Create(&[]model.Config{
		{Key: "max_distribute", Value: "123"},
		{Key: "region_other_max", Value: "old-region"},
		{Key: "dist_region_other_max", Value: "new-region"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateRenamedConfigs(db); err != nil {
		t.Fatal(err)
	}
	var moved model.Config
	if err := db.Where("key = ?", "dist_max_nodes").First(&moved).Error; err != nil {
		t.Fatal(err)
	}
	if moved.Value != "123" {
		t.Fatalf("moved value = %q, want 123", moved.Value)
	}
	var region model.Config
	if err := db.Where("key = ?", "dist_region_other_max").First(&region).Error; err != nil {
		t.Fatal(err)
	}
	if region.Value != "new-region" {
		t.Fatalf("existing new key overwritten: %q", region.Value)
	}
	var oldCount int64
	if err := db.Model(&model.Config{}).Where("key IN ?", []string{"max_distribute", "region_other_max"}).Count(&oldCount).Error; err != nil {
		t.Fatal(err)
	}
	if oldCount != 0 {
		t.Fatalf("retired keys still present: %d", oldCount)
	}
}

func TestSQLiteRetentionIndexesCreated(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "idx.sqlite")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.NodeInitialCheck{}, &model.NodeDeepCheck{}, &model.SourceFetchHistory{},
		&model.NodeSource{}, &model.Source{}, &model.CheckerRun{}); err != nil {
		t.Fatal(err)
	}
	if err := createIndexes(db); err != nil {
		t.Fatal(err)
	}
	indexNames := func(table string) map[string]bool {
		t.Helper()
		var rows []struct {
			Name string `gorm:"column:name"`
		}
		if err := db.Raw(fmt.Sprintf("PRAGMA index_list('%s')", table)).Scan(&rows).Error; err != nil {
			t.Fatal(err)
		}
		set := make(map[string]bool, len(rows))
		for _, r := range rows {
			set[r.Name] = true
		}
		return set
	}
	nic := indexNames("node_initial_checks")
	ndc := indexNames("node_deep_checks")
	sfh := indexNames("source_fetch_histories")
	for _, want := range []string{"idx_nic_checked_at_id", "idx_nic_node_time", "idx_nic_node_tag_time"} {
		if !nic[want] {
			t.Errorf("node_initial_checks missing index %s: %v", want, nic)
		}
	}
	for _, want := range []string{"idx_ndc_checked_at_id", "idx_ndc_node_time", "idx_ndc_node_tag_time"} {
		if !ndc[want] {
			t.Errorf("node_deep_checks missing index %s: %v", want, ndc)
		}
	}
	for _, want := range []string{"idx_sfh_fetched_at_id", "idx_sfh_source_success_time"} {
		if !sfh[want] {
			t.Errorf("source_fetch_histories missing index %s: %v", want, sfh)
		}
	}
}
