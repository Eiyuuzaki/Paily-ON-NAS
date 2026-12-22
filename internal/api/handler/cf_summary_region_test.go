package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R10: NULL and ” regions both display as '其他' and must aggregate
// into one group, not two.
func TestSummaryMergesNullAndEmptyRegions(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.CFAccount{}, &model.Config{}, &model.Node{}); err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		`CREATE TABLE node_initial_checks (node_id text, checked_at datetime)`,
		`CREATE TABLE node_deep_checks (node_id text, checked_at datetime, source text)`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			t.Fatal(err)
		}
	}

	accountID := uuid.New()
	if err := db.Create(&model.CFAccount{ID: accountID, Name: "a", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	for i, region := range []any{nil, "", "HK"} {
		if err := db.Exec(
			`INSERT INTO nodes (id, hash, protocol, server, raw, alive, region, cf_account_id)
			 VALUES (?, ?, 'vless', '192.0.2.1', '{}', true, ?, ?)`,
			uuid.New().String(), uuid.NewString(), region, accountID.String(),
		).Error; err != nil {
			t.Fatalf("insert node %d: %v", i, err)
		}
	}

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/cf/summary", nil)
	NewCFHandler(db).Summary(c)
	if w.Code != http.StatusOK {
		t.Fatalf("summary status = %d, body %s", w.Code, w.Body.String())
	}
	var body struct {
		EgressRegions []struct {
			Region string `json:"region"`
			Cnt    int64  `json:"cnt"`
		} `json:"egress_regions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.EgressRegions) != 2 {
		t.Fatalf("egress_regions = %+v, want 2 groups (其他 merged)", body.EgressRegions)
	}
	for _, r := range body.EgressRegions {
		switch r.Region {
		case "其他":
			if r.Cnt != 2 {
				t.Fatalf("其他 cnt = %d, want 2 (NULL + '')", r.Cnt)
			}
		case "HK":
			if r.Cnt != 1 {
				t.Fatalf("HK cnt = %d, want 1", r.Cnt)
			}
		default:
			t.Fatalf("unexpected region group %+v", r)
		}
	}
}
