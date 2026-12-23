package checker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

func TestUrgentEnqueueSourceExpansionDedupesOverlappingSources(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{
		Logger: logger.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})

	if err := db.AutoMigrate(&model.Node{}, &model.NodeSource{}, &model.Config{}, &model.UrgentCheck{}); err != nil {
		t.Fatal(err)
	}

	const nodeCount = 3000
	nodes := make([]model.Node, 0, nodeCount)
	for i := 0; i < nodeCount; i++ {
		id := uuid.New()
		nodes = append(nodes, model.Node{
			ID:       id,
			Hash:     id.String(),
			Server:   "8.8.8.8",
			Protocol: "http",
			Raw:      `{"server":"8.8.8.8"}`,
			Port:     443,
		})
	}
	if err := db.CreateInBatches(nodes, 500).Error; err != nil {
		t.Fatal(err)
	}

	srcA, srcB := uuid.New(), uuid.New()
	rows := make([]model.NodeSource, 0, nodeCount*2)
	for _, node := range nodes {
		rows = append(rows,
			model.NodeSource{NodeID: node.ID, SourceID: srcA},
			model.NodeSource{NodeID: node.ID, SourceID: srcB},
		)
	}
	if err := db.CreateInBatches(rows, 500).Error; err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body := fmt.Sprintf(`{"source_ids":[%q,%q]}`, srcA, srcB)
	c.Request = httptest.NewRequest(http.MethodPost, "/urgent", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	h := NewHandler(db, nil, nil, nil, nil, nil)
	h.UrgentEnqueue(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d; body: %s", http.StatusOK, w.Code, w.Body.String())
	}

	var response struct {
		FromSources *int `json:"from_sources"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v; body: %s", err, w.Body.String())
	}
	if response.FromSources == nil {
		t.Fatalf("response missing from_sources; body: %s", w.Body.String())
	}
	if *response.FromSources != nodeCount {
		t.Fatalf("expected from_sources to be %d, got %d; body: %s", nodeCount, *response.FromSources, w.Body.String())
	}
}
