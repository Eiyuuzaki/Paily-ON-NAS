package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R10-10: count and page queries are independent chains; the filtered
// total and the ordered page must agree.
func TestFetchLogListCountAndPageAgree(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "logs.sqlite")),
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
	if err := db.AutoMigrate(&model.SourceFetchHistory{}); err != nil {
		t.Fatal(err)
	}
	sid := uuid.New()
	now := time.Now()
	for i := 0; i < 3; i++ {
		if err := db.Create(&model.SourceFetchHistory{
			SourceID: sid, Success: true, NodeCount: i,
			FetchedAt: now.Add(time.Duration(i) * time.Minute),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.SourceFetchHistory{
		SourceID: uuid.New(), Success: true, NodeCount: 99, FetchedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}

	h := &LogHandler{db: db}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/logs/fetch", nil)
	sourceID := openapi_types.UUID(sid)
	page, limit := 1, 2
	h.FetchList(c, api.LogFetchListParams{SourceId: &sourceID, Page: &page, Limit: &limit})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp api.FetchLogListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Pagination.Total != 3 {
		t.Fatalf("total = %v, want 3", resp.Pagination.Total)
	}
	if len(resp.Data) != 2 || resp.Data[0].NodeCount == nil || *resp.Data[0].NodeCount != 2 {
		t.Fatalf("page = %+v, want newest first (node_count 2)", resp.Data)
	}
}
