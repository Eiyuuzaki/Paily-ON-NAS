package handler

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// A11: a lookup that started under the old token must not bind after
// rotation — the binding write re-reads the token under tokenFileMu.
func TestResolveAccountTagRejectsStaleToken(t *testing.T) {
	id := uuid.New()
	dir := t.TempDir()
	t.Setenv("CF_TOKEN_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, id.String()+".token"), []byte("new-token"), 0600); err != nil {
		t.Fatal(err)
	}
	// No DB steps: the stale-token path must error before any write.
	h := NewCFHandler(dbtest.Open(t))
	_, err := h.resolveAccountTag(context.Background(), id, "", []string{"A"}, sha256.Sum256([]byte("old-token")))
	if err == nil || !strings.Contains(err.Error(), "token changed during account lookup") {
		t.Fatalf("err = %v, want stale-token rejection", err)
	}
}

// A10: creating an account converges node ownership in the same
// transaction and triggers a rebuild after commit.
func TestCreateAccountConvergesAssignments(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cf.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.CFAccount{}, &model.Node{}); err != nil {
		t.Fatal(err)
	}

	nodeID := uuid.New()
	node := model.Node{
		ID: nodeID, Hash: "h1", Protocol: "vless",
		Server: "entry.example.com", Raw: `{"server":"entry.example.com","type":"vless"}`,
	}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}

	h := NewCFHandler(db)
	rebuilt := false
	h.SetRebuildTrigger(func(context.Context) { rebuilt = true })
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body := `{"name":"acct","role":"main","node_hosts":"entry.example.com","enabled":false}`
	c.Request = httptest.NewRequest(http.MethodPost, "/cf/accounts", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	h.CreateAccount(c)
	if w.Code != http.StatusOK {
		t.Fatalf("create status = %d body=%s", w.Code, w.Body.String())
	}
	if !rebuilt {
		t.Fatal("rebuild not triggered after create")
	}
	var got model.Node
	if err := db.First(&got, "id = ?", nodeID).Error; err != nil {
		t.Fatal(err)
	}
	if got.CFAccountID == nil {
		t.Fatal("matching node has no owner after account creation")
	}
}
