package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func serveOwnershipAudit(t *testing.T, method string, id uuid.UUID, body string, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Handle(method, "/accounts/:id", handler)
	req := httptest.NewRequest(method, "/accounts/"+id.String(), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func openOwnershipAuditDB(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return db
}

func TestUpdateAccountOwnershipTransactionAuditD21(t *testing.T) {
	const oldHosts = "typo.example.com"
	const newHosts = "relay.example.com"
	for _, tc := range []struct {
		name, body, wantHosts string
		fail, dropNodes       bool
		status, rebuild       int
		enabled               bool
	}{
		{"commit", `{"node_hosts":"relay.example.com"}`, newHosts, false, false, http.StatusOK, 1, true},
		{"rollback", `{"node_hosts":"relay.example.com"}`, oldHosts, true, false, http.StatusInternalServerError, 0, true},
		{"unchanged", `{"node_hosts":"typo.example.com"}`, oldHosts, false, true, http.StatusOK, 0, true},
		{"enabled only", `{"enabled":false}`, oldHosts, false, true, http.StatusOK, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ownership.sqlite")
			db := openOwnershipAuditDB(t, path)
			observer := openOwnershipAuditDB(t, path)
			if err := db.AutoMigrate(&model.CFAccount{}); err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`CREATE TABLE nodes (id TEXT PRIMARY KEY, raw TEXT, server TEXT, cf_account_id TEXT, archived_at DATETIME, updated_at DATETIME)`).Error; err != nil {
				t.Fatal(err)
			}
			broad, target, node := uuid.New(), uuid.New(), uuid.New()
			accounts := []model.CFAccount{
				{ID: broad, Name: "broad", Health: "ok", NodeHosts: "example.com", Enabled: true},
				{ID: target, Name: "target", NodeHosts: oldHosts, Enabled: true, WorkerName: "keep", Health: "degraded"},
			}
			if err := db.Create(&accounts).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`INSERT INTO nodes (id, raw, server, cf_account_id) VALUES (?, '{}', 'relay.example.com', ?)`, node, broad).Error; err != nil {
				t.Fatal(err)
			}
			if tc.fail {
				// Reject convergence after the account update to verify rollback (audit D-21).
				if err := db.Exec(`CREATE TRIGGER reject_assignment BEFORE UPDATE OF cf_account_id ON nodes BEGIN SELECT RAISE(ABORT, 'assignment rejected'); END`).Error; err != nil {
					t.Fatal(err)
				}
			}
			if tc.dropNodes {
				if err := db.Exec(`DROP TABLE nodes`).Error; err != nil {
					t.Fatal(err)
				}
			}
			rebuilt := 0
			h := NewCFHandler(db)
			h.SetRebuildTrigger(func(context.Context) {
				rebuilt++
				// A separate connection must see committed state at rebuild time (audit D-21).
				var committed model.CFAccount
				if err := observer.First(&committed, "id = ?", target).Error; err != nil {
					t.Fatal(err)
				}
				if committed.NodeHosts != tc.wantHosts || committed.Enabled != tc.enabled {
					t.Fatalf("rebuild saw uncommitted account: %+v", committed)
				}
				if !tc.dropNodes {
					var committedNode struct {
						CFAccountID *uuid.UUID
					}
					if err := observer.Table("nodes").Select("cf_account_id").Where("id = ?", node).Scan(&committedNode).Error; err != nil {
						t.Fatal(err)
					}
					if committedNode.CFAccountID == nil || *committedNode.CFAccountID != target {
						t.Fatalf("rebuild saw uncommitted owner: %v", committedNode.CFAccountID)
					}
				}
			})
			w := serveOwnershipAudit(t, http.MethodPut, target, tc.body, h.UpdateAccount)
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.status, w.Body.String())
			}
			if rebuilt != tc.rebuild {
				t.Fatalf("rebuilds=%d want=%d", rebuilt, tc.rebuild)
			}
			var stored model.CFAccount
			if err := db.First(&stored, "id = ?", target).Error; err != nil {
				t.Fatal(err)
			}
			wantHealth := "degraded"
			if tc.wantHosts == newHosts {
				wantHealth = "unknown"
				var previous model.CFAccount
				if err := db.First(&previous, "id = ?", broad).Error; err != nil {
					t.Fatal(err)
				}
				if previous.Health != "unknown" || previous.LastCheckAt != nil || stored.LastCheckAt != nil {
					t.Fatal("both affected accounts must await a new check")
				}
			}
			if stored.NodeHosts != tc.wantHosts || stored.Enabled != tc.enabled ||
				stored.Health != wantHealth || stored.WorkerName != "keep" {
				t.Fatalf("unexpected persisted account: %+v", stored)
			}
			if !tc.dropNodes {
				var storedNode struct {
					CFAccountID *uuid.UUID
				}
				if err := db.Table("nodes").Select("cf_account_id").Where("id = ?", node).Scan(&storedNode).Error; err != nil {
					t.Fatal(err)
				}
				want := target
				if tc.fail {
					want = broad
				}
				if storedNode.CFAccountID == nil || *storedNode.CFAccountID != want {
					t.Fatalf("persisted owner=%v want=%s", storedNode.CFAccountID, want)
				}
			}
		})
	}
}

func TestManualLegacyHealth(t *testing.T) {
	db := openOwnershipAuditDB(t, filepath.Join(t.TempDir(), "legacy.sqlite"))
	if err := db.AutoMigrate(&model.CFAccount{}, &model.Node{}); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if err := db.Exec("INSERT INTO cf_accounts (id,name,enabled,health) VALUES (?,?,true,'ok')", id, "fixture").Error; err != nil {
		t.Fatal(err)
	}
	w := serveOwnershipAudit(t, http.MethodPost, id, "", NewCFHandler(db).CheckAccount)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"health":"unknown"`) {
		t.Fatalf("legacy check did not publish, status=%d", w.Code)
	}
}
