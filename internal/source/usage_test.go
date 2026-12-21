package source

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestFailedDailyUsagePreservesCumulativeBaseline(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{SQL: "BEGIN", Write: true}, dbtest.Step{SQL: "sources", Columns: "upload download total", Rows: []dbtest.Row{{int64(3), int64(1), int64(0)}}}, dbtest.Step{SQL: "source_traffic_daily", Err: dbtest.ErrRead}, dbtest.Step{SQL: "ROLLBACK", Write: true})
	err := NewService(db, NoopCleanup{}).UpdateUsage(context.Background(), uuid.New(), "", 7, 10, 0, 0)
	if !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("ledger failure was lost: %v", err)
	}
}

func TestUpdateUsageNegativeValuesReturnInvalidUsage(t *testing.T) {
	tests := []struct {
		name     string
		upload   int64
		download int64
		total    int64
		expire   int64
	}{
		{name: "upload", upload: -1},
		{name: "download", download: -1},
		{name: "total", total: -1},
		{name: "expire", expire: -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := dbtest.Open(t)
			err := NewService(db, NoopCleanup{}).UpdateUsage(
				context.Background(), uuid.New(), "",
				tt.upload, tt.download, tt.total, tt.expire,
			)
			if !errors.Is(err, ErrInvalidUsage) {
				t.Fatalf("expected ErrInvalidUsage, got %v", err)
			}
		})
	}
}

// F1-8: corrupt stored fields heal per-field and the ledger takes the
// healed-baseline delta. Real SQLite read-back pins the written values; a
// whole-baseline reset would book the full counters in the corrupt-total
// case and fail here.
func TestUpdateUsageCorruptBaselineSelfHeals(t *testing.T) {
	tests := []struct {
		name               string
		upload             int64
		download           int64
		total              int64
		expire             int64
		reportUpload       int64
		reportDownload     int64
		reportTotal        int64
		reportExpire       int64
		wantLedgerUpload   int64
		wantLedgerDownload int64
		wantSourceUpload   int64
		wantSourceDownload int64
		wantSourceTotal    int64
		wantSourceExpire   int64
	}{
		{
			name:               "corrupt counter is booked as full amount",
			upload:             -1,
			download:           0,
			total:              0,
			expire:             0,
			reportUpload:       7,
			reportDownload:     10,
			reportTotal:        0,
			reportExpire:       0,
			wantLedgerUpload:   7,
			wantLedgerDownload: 10,
			wantSourceUpload:   7,
			wantSourceDownload: 10,
			wantSourceTotal:    0,
			wantSourceExpire:   0,
		},
		{
			name:               "valid baseline books counter deltas and preserves expiry",
			upload:             100,
			download:           50,
			total:              1000,
			expire:             9999999999,
			reportUpload:       130,
			reportDownload:     80,
			reportTotal:        1000,
			reportExpire:       0,
			wantLedgerUpload:   30,
			wantLedgerDownload: 30,
			wantSourceUpload:   130,
			wantSourceDownload: 80,
			wantSourceTotal:    1000,
			wantSourceExpire:   9999999999,
		},
		{
			name:               "corrupt total preserves valid counter baseline and expiry",
			upload:             100,
			download:           50,
			total:              -5,
			expire:             9999999999,
			reportUpload:       130,
			reportDownload:     80,
			reportTotal:        1000,
			reportExpire:       0,
			wantLedgerUpload:   30,
			wantLedgerDownload: 30,
			wantSourceUpload:   130,
			wantSourceDownload: 80,
			wantSourceTotal:    1000,
			wantSourceExpire:   9999999999,
		},
		{
			name:               "corrupt expiry resets counters and books full amount",
			upload:             100,
			download:           50,
			total:              1000,
			expire:             -1,
			reportUpload:       130,
			reportDownload:     80,
			reportTotal:        1000,
			reportExpire:       9999999999,
			wantLedgerUpload:   130,
			wantLedgerDownload: 80,
			wantSourceUpload:   130,
			wantSourceDownload: 80,
			wantSourceTotal:    1000,
			wantSourceExpire:   9999999999,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "usage.db")), &gorm.Config{Logger: logger.Discard})
			if err != nil {
				t.Fatalf("open sqlite database: %v", err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatalf("db.DB: %v", err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })

			if err := db.AutoMigrate(&model.Source{}, &model.SourceTrafficDaily{}); err != nil {
				t.Fatalf("migrate models: %v", err)
			}

			id := uuid.New()
			source := model.Source{
				ID:       id,
				Type:     "node",
				Content:  "x",
				Status:   "active",
				Upload:   tt.upload,
				Download: tt.download,
				Total:    tt.total,
				Expire:   tt.expire,
			}
			if err := db.Create(&source).Error; err != nil {
				t.Fatalf("create source: %v", err)
			}

			service := NewService(db, NoopCleanup{})
			if err := service.UpdateUsage(
				context.Background(),
				id, "",
				tt.reportUpload,
				tt.reportDownload,
				tt.reportTotal,
				tt.reportExpire,
			); err != nil {
				t.Fatalf("update usage: %v", err)
			}

			var daily model.SourceTrafficDaily
			if err := db.Where("source_id = ?", id).First(&daily).Error; err != nil {
				t.Fatalf("read source traffic daily row: %v", err)
			}
			if daily.Upload != tt.wantLedgerUpload {
				t.Errorf("ledger upload = %d, want %d", daily.Upload, tt.wantLedgerUpload)
			}
			if daily.Download != tt.wantLedgerDownload {
				t.Errorf("ledger download = %d, want %d", daily.Download, tt.wantLedgerDownload)
			}

			var got model.Source
			if err := db.First(&got, "id = ?", id).Error; err != nil {
				t.Fatalf("read updated source: %v", err)
			}
			if got.Upload != tt.wantSourceUpload {
				t.Errorf("source upload = %d, want %d", got.Upload, tt.wantSourceUpload)
			}
			if got.Download != tt.wantSourceDownload {
				t.Errorf("source download = %d, want %d", got.Download, tt.wantSourceDownload)
			}
			if got.Total != tt.wantSourceTotal {
				t.Errorf("source total = %d, want %d", got.Total, tt.wantSourceTotal)
			}
			if got.Expire != tt.wantSourceExpire {
				t.Errorf("source expire = %d, want %d", got.Expire, tt.wantSourceExpire)
			}
		})
	}
}

// A dropped report (stale counters or an older billing period) must still
// persist the healed baseline exactly once: without that write the corrupt
// stored value survives and every later report re-warns. The dropped report
// itself credits nothing.
func TestUpdateUsageHealsBaselineOnDroppedReport(t *testing.T) {
	openDB := func(t *testing.T) *gorm.DB {
		t.Helper()

		db, err := gorm.Open(
			sqlite.Open(filepath.Join(t.TempDir(), "usage.db")),
			&gorm.Config{Logger: logger.Discard},
		)
		if err != nil {
			t.Fatalf("open sqlite database: %v", err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("db.DB: %v", err)
		}
		t.Cleanup(func() { _ = sqlDB.Close() })
		if err := db.AutoMigrate(&model.Source{}, &model.SourceTrafficDaily{}); err != nil {
			t.Fatalf("auto migrate: %v", err)
		}
		return db
	}

	seedSource := func(t *testing.T, db *gorm.DB) uuid.UUID {
		t.Helper()

		id := uuid.New()
		if err := db.Create(&model.Source{
			ID:       id,
			Type:     "node",
			Content:  "x",
			Status:   "active",
			Upload:   -1,
			Download: 50,
			Total:    1000,
			Expire:   9999999999,
		}).Error; err != nil {
			t.Fatalf("create source: %v", err)
		}
		return id
	}

	assertHealedBaseline := func(t *testing.T, db *gorm.DB, id uuid.UUID) {
		t.Helper()

		var daily model.SourceTrafficDaily
		err := db.Where("source_id = ?", id).First(&daily).Error
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("expected no daily usage row after dropped report, got %v", err)
		}

		var got model.Source
		if err := db.First(&got, "id = ?", id).Error; err != nil {
			t.Fatalf("read healed source: %v", err)
		}
		if got.Upload != 0 || got.Download != 50 || got.Total != 1000 || got.Expire != 9999999999 {
			t.Fatalf(
				"unexpected healed baseline: upload=%d download=%d total=%d expire=%d",
				got.Upload,
				got.Download,
				got.Total,
				got.Expire,
			)
		}
	}

	t.Run("stale", func(t *testing.T) {
		db := openDB(t)
		id := seedSource(t, db)
		service := NewService(db, NoopCleanup{})

		if err := service.UpdateUsage(
			context.Background(),
			id, "",
			10,
			40,
			1000,
			9999999999,
		); err != nil {
			t.Fatalf("update usage with stale report: %v", err)
		}
		assertHealedBaseline(t, db, id)

		if err := service.UpdateUsage(
			context.Background(),
			id, "",
			10,
			80,
			1000,
			9999999999,
		); err != nil {
			t.Fatalf("update usage after stale report: %v", err)
		}

		var daily model.SourceTrafficDaily
		if err := db.Where("source_id = ?", id).First(&daily).Error; err != nil {
			t.Fatalf("read daily usage: %v", err)
		}
		if daily.Upload != 10 || daily.Download != 30 {
			t.Fatalf(
				"unexpected daily usage: upload=%d download=%d",
				daily.Upload,
				daily.Download,
			)
		}

		var got model.Source
		if err := db.First(&got, "id = ?", id).Error; err != nil {
			t.Fatalf("read updated source: %v", err)
		}
		if got.Upload != 10 || got.Download != 80 {
			t.Fatalf(
				"unexpected updated baseline: upload=%d download=%d",
				got.Upload,
				got.Download,
			)
		}
	})

	t.Run("older-period", func(t *testing.T) {
		db := openDB(t)
		id := seedSource(t, db)
		service := NewService(db, NoopCleanup{})

		if err := service.UpdateUsage(
			context.Background(),
			id, "",
			10,
			40,
			1000,
			8888888888,
		); err != nil {
			t.Fatalf("update usage with older-period report: %v", err)
		}
		assertHealedBaseline(t, db, id)
	})
}

func TestUpdateUsageMissingSourceReturnsSourceDeleted(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "sources",
			Columns: "upload download total expire",
			Rows:    []dbtest.Row{},
		},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)

	err := NewService(db, NoopCleanup{}).UpdateUsage(
		context.Background(), uuid.New(), "", 7, 10, 0, 0,
	)
	if !errors.Is(err, ErrSourceDeleted) {
		t.Fatalf("expected ErrSourceDeleted, got %v", err)
	}
}
