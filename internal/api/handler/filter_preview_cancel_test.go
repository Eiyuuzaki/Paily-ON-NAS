package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	strs "strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openPreviewCancelDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "preview.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.Node{}, &model.NodeDeepCheck{}, &model.NodeSource{},
		&model.Source{}, &model.NodeInitialCheck{},
	); err != nil {
		t.Fatal(err)
	}
	nodes := make([]model.Node, 40)
	for i := range nodes {
		nodes[i] = model.Node{
			ID: uuid.New(), Hash: uuid.NewString(), Server: fmt.Sprintf("192.0.2.%d", i+1),
			Protocol: "vmess", Raw: "{}", Alive: true, Score: 0.5, Region: "HK",
		}
	}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func TestPreviewNodesStopsLoopOnContextCancellation(t *testing.T) {
	db := openPreviewCancelDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cancelled := false
	hook := func(tx *gorm.DB) {
		if !cancelled && strs.Contains(tx.Statement.SQL.String(), "ic.node_id") {
			cancelled = true
			cancel()
		}
	}
	if err := db.Callback().Row().After("gorm:row").Register("test_cancel_after_preload_row", hook); err != nil {
		t.Fatal(err)
	}
	res, err := previewNodes(ctx, db, "Latency > 99", 101)
	if !cancelled {
		t.Fatal("fixture callback did not cancel context during preloads")
	}
	if !errors.Is(err, context.Canceled) || res != nil {
		t.Fatalf("previewNodes = (%d results, %v), want (nil, context.Canceled)", len(res), err)
	}
}

func TestPreviewHandlerDoesNotWriteServerErrorOnCancelledContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openPreviewCancelDB(t)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/filter/preview",
		strs.NewReader(`{"target":"node","expr":"Score > 99"}`))
	req.Header.Set("Content-Type", "application/json")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Request = req.WithContext(ctx)

	(&FilterHandler{db: db}).Preview(c)
	if w.Body.Len() != 0 || w.Code == http.StatusInternalServerError {
		t.Fatalf("cancelled request wrote response: status=%d body=%q", w.Code, w.Body.String())
	}
}
