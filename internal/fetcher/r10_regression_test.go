package fetcher

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func r10FetcherDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "fetcher.sqlite")),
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
	if err := db.AutoMigrate(&model.Source{}, &model.FetchInbox{}); err != nil {
		t.Fatal(err)
	}
	return db
}

// R10-1: success A -> failure B -> success A inside the tombstone window
// is a recovery, not a retry: the intervening processed B supersedes
// A's tombstone. A plain retry with nothing in between still dedupes.
func TestPostResultsRecoveryAfterInterveningFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := r10FetcherDB(t)
	srcID := uuid.New()
	if err := db.Create(&model.Source{
		ID: srcID, Type: "subscribe", Content: "https://example.invalid/sub",
		ContentHash: "hash-a", Status: "active",
	}).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	success := `{"results":[{"source_id":"` + srcID.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"node.invalid","port":443}]}]}`
	failure := `{"results":[{"source_id":"` + srcID.String() + `","success":false,"node_count":0}]}`

	markProcessed := func(at time.Time) {
		t.Helper()
		if err := db.Model(&model.FetchInbox{}).
			Where("processed_at IS NULL").
			Update("processed_at", at).Error; err != nil {
			t.Fatal(err)
		}
	}
	post := func(body, want string) {
		t.Helper()
		w := postFetchResults(t, r, body)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("POST status=%d body=%s, want %s", w.Code, w.Body.String(), want)
		}
	}

	now := time.Now()
	post(success, `"processed":1`)
	markProcessed(now)
	post(success, `"processed":0`) // plain retry: tombstone holds
	post(failure, `"processed":1`)
	markProcessed(now.Add(time.Minute))
	post(success, `"processed":1`) // recovery after B: admitted again
}

// R10-2: a fetcher-echoed content_hash is stored as the usage version
// even when the source has since switched content; without it the
// admission-time version is stamped (legacy fallback).
func TestPostResultsStoresFetcherContentHash(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := r10FetcherDB(t)
	srcID := uuid.New()
	if err := db.Create(&model.Source{
		ID: srcID, Type: "subscribe", Content: "https://new.example.invalid/sub",
		ContentHash: "hash-new", Status: "active",
	}).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	stale := `{"results":[{"source_id":"` + srcID.String() + `","success":true,"node_count":0,"content_hash":"hash-old","usage_info":{"upload":900,"download":0,"total":1000,"expire":1900000000}}]}`
	w := postFetchResults(t, r, stale)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	legacy := `{"results":[{"source_id":"` + srcID.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"node.invalid","port":443}]}]}`
	w = postFetchResults(t, r, legacy)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	var rows []model.FetchInbox
	if err := db.Order("queue_position").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("inbox rows = %d, want 2", len(rows))
	}
	if rows[0].ContentHash != "hash-old" {
		t.Fatalf("fetcher-echoed hash overwritten at admission: %q, want hash-old", rows[0].ContentHash)
	}
	if rows[1].ContentHash != "hash-new" {
		t.Fatalf("legacy row hash = %q, want admission stamp hash-new", rows[1].ContentHash)
	}
}
