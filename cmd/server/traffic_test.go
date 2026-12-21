package main

import (
	"encoding/json"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSubscriptionUsageLedger(t *testing.T) {
	db := pgtest.Open(t)
	id := uuid.New()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.Create(&model.Source{ID: id, Type: "subscribe", Content: "test", ContentHash: model.ContentHashFor("test"), UsageEpoch: model.ContentHashFor("test"), Priority: 1, Upload: 10, Download: 20, Total: 1000}).Error)
	must(db.Create(&model.SourceTrafficStat{SourceID: id, Upload: 999, RecordedAt: time.Now()}).Error)
	svc := source.NewService(db, node.NewService(db))
	read := func(wantUp, wantDown int, deleted bool) {
		t.Helper()
		for _, period := range []string{"day", "week", "month", "all"} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/?range="+period, nil)
			trafficStats(db, wantUp == 0)(c)
			var r struct {
				Metric  string
				Range   string
				Total   int `json:"total_upload"`
				Down    int `json:"total_download"`
				Sources []struct {
					Priority *int
					Deleted  bool   `json:"source_deleted"`
					ID       string `json:"source_id"`
				}
			}
			must(json.Unmarshal(w.Body.Bytes(), &r))
			if w.Code != 200 || r.Metric != "subscription_usage_delta" || r.Total != wantUp || r.Down != wantDown || r.Range != period {
				t.Fatal(w.Body.String())
			}
			if wantUp == 0 {
				if len(r.Sources) != 0 {
					t.Fatal(r)
				}
				continue
			}
			if len(r.Sources) != 1 {
				t.Fatal(r)
			}
			item := r.Sources[0]
			if item.ID != id.String() || item.Deleted != deleted || (item.Priority == nil) != deleted || (!deleted && *item.Priority != 1) {
				t.Fatal(w.Body.String())
			}
		}
	}
	read(0, 0, false)
	must(svc.UpdateUsage(t.Context(), id, "", 40, 55, 1000, 0))
	read(30, 35, false)
	must(svc.Delete(t.Context(), id))
	read(30, 35, true)
}

// SQLite-runnable counterpart: the endpoint reads only the daily ledger,
// labels orphan rows as deleted with null priority, and ignores the mihomo
// snapshot table entirely.
func TestTrafficStatsLabelsDeletedSourcesSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Source{}, &model.SourceTrafficDaily{}, &model.SourceTrafficStat{}); err != nil {
		t.Fatal(err)
	}
	live, gone := uuid.New(), uuid.New()
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for _, row := range []any{
		&model.Source{ID: live, Type: "subscribe", Content: "live", ContentHash: model.ContentHashFor("live"), Priority: 2},
		&model.SourceTrafficDaily{SourceID: live, Day: today, Upload: 10, Download: 5, UpdatedAt: now},
		&model.SourceTrafficDaily{SourceID: gone, Day: today, Upload: 7, Download: 3, UpdatedAt: now},
		&model.SourceTrafficStat{SourceID: live, Upload: 999, Download: 999, RecordedAt: now},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/?range=all", nil)
	trafficStats(db, false)(c)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var r struct {
		Metric string `json:"metric"`
		Up     int64  `json:"total_upload"`
		Down   int64  `json:"total_download"`
		Items  []struct {
			ID       string `json:"source_id"`
			Priority *int   `json:"priority"`
			Deleted  bool   `json:"source_deleted"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Metric != "subscription_usage_delta" || r.Up != 17 || r.Down != 8 || len(r.Items) != 2 {
		t.Fatalf("unexpected response: %s", w.Body.String())
	}
	for _, item := range r.Items {
		switch item.ID {
		case live.String():
			if item.Deleted || item.Priority == nil || *item.Priority != 2 {
				t.Fatalf("live item mislabeled: %+v", item)
			}
		case gone.String():
			if !item.Deleted || item.Priority != nil {
				t.Fatalf("deleted item mislabeled: %+v", item)
			}
		default:
			t.Fatalf("unexpected item %+v", item)
		}
	}
}

func TestSubscriptionUsageLedgerSQLiteDownloadDelta(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:download_delta?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	// shared-cache in-memory DBs are process-wide; a distinct name keeps each test's ledger isolated.
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.Source{}, &model.SourceTrafficDaily{}, &model.SourceTrafficStat{}); err != nil {
		t.Fatal(err)
	}

	id := uuid.New()
	if err := db.Create(&model.Source{
		ID: id, Type: "subscribe", Content: "dl", ContentHash: model.ContentHashFor("dl"),
		// Established usage epoch: the seeded counters are this
		// content version's baseline, so deltas book normally (A5).
		UsageEpoch: model.ContentHashFor("dl"),
		Priority:   1, Upload: 10, Download: 20, Total: 1000,
	}).Error; err != nil {
		t.Fatal(err)
	}
	svc := source.NewService(db, node.NewService(db))

	read := func(wantUp, wantDown int) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/?range=all", nil)
		trafficStats(db, false)(c)
		var r struct {
			Range string `json:"range"`
			Up    int    `json:"total_upload"`
			Down  int    `json:"total_download"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || r.Range != "all" || r.Up != wantUp || r.Down != wantDown {
			t.Fatalf("response = %s, want range=all upload=%d download=%d", w.Body.String(), wantUp, wantDown)
		}
	}

	if err := svc.UpdateUsage(t.Context(), id, "", 40, 55, 1000, 0); err != nil {
		t.Fatal(err)
	}
	read(30, 35)

	if err := svc.UpdateUsage(t.Context(), id, "", 45, 55, 1000, 0); err != nil {
		t.Fatal(err)
	}
	read(35, 35)
}

func TestTrafficStatsUnknownRangeDefaultsToAllSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:unknown_range?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.Source{}, &model.SourceTrafficDaily{}, &model.SourceTrafficStat{}); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	localNow := now.In(time.Local)
	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, localNow.Location())
	id := uuid.New()
	if err := db.Create(&[]model.SourceTrafficDaily{
		{SourceID: id, Day: today, Upload: 10, UpdatedAt: now},
		{SourceID: id, Day: today.AddDate(0, 0, -60), Upload: 7, UpdatedAt: now},
	}).Error; err != nil {
		t.Fatal(err)
	}

	read := func(period, wantRange string, wantUpload int) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/?range="+period, nil)
		trafficStats(db, false)(c)
		var r struct {
			Range string `json:"range"`
			Up    int    `json:"total_upload"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || r.Range != wantRange || r.Up != wantUpload {
			t.Fatalf("response = %s, want range=%s upload=%d", w.Body.String(), wantRange, wantUpload)
		}
	}

	read("bogus", "all", 17)
	read("month", "month", 10)
}
