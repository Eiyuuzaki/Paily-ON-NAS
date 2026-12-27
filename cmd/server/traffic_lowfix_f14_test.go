package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// F14: range=all with more distinct sources than one IN chunk (5000)
// must still answer 200 with correct totals and deleted-source labels.
// On PostgreSQL the unchunked form died at 65536 bind parameters.
func TestTrafficStatsManySourcesChunked(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:traffic_f14?mode=memory&cache=shared"),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Source{}, &model.SourceTrafficDaily{}); err != nil {
		t.Fatal(err)
	}
	const n = 6001 // > one 5000 chunk; half the sources are deleted
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	daily := make([]model.SourceTrafficDaily, 0, n)
	var sources []model.Source
	for i := 0; i < n; i++ {
		id := uuid.New()
		daily = append(daily, model.SourceTrafficDaily{SourceID: id, Day: today, Upload: 1, Download: 2, UpdatedAt: now})
		if i%2 == 0 {
			content := fmt.Sprintf("src-%d", i)
			sources = append(sources, model.Source{ID: id, Type: "node", Content: content,
				ContentHash: model.ContentHashFor(content), Identifier: content, Priority: 1})
		}
	}
	if err := db.CreateInBatches(&sources, 500).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.CreateInBatches(&daily, 500).Error; err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/?range=all", nil)
	trafficStats(db, false)(c)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%.200s", w.Code, w.Body.String())
	}
	var r struct {
		Up    int64 `json:"total_upload"`
		Down  int64 `json:"total_download"`
		Items []struct {
			Deleted bool `json:"source_deleted"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Up != n || r.Down != 2*n || len(r.Items) != n {
		t.Fatalf("up=%d down=%d items=%d, want %d/%d/%d", r.Up, r.Down, len(r.Items), n, 2*n, n)
	}
	deleted := 0
	for _, it := range r.Items {
		if it.Deleted {
			deleted++
		}
	}
	if want := n - len(sources); deleted != want {
		t.Fatalf("deleted labels = %d, want %d", deleted, want)
	}
}
