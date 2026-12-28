package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	sourcePkg "github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestSourceHandlerIgnoreDead(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("toggles ignore_dead and returns zero alive_node_count", func(t *testing.T) {
		db := openIgnoreDeadTestDB(t)
		sourceID := createIgnoreDeadTestSource(t, db)
		handler := &SourceHandler{svc: sourcePkg.NewService(db, nil)}

		recorder := callIgnoreDead(handler, sourceID.String(), `{"ignore_dead":true}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("POST ignore_dead=true status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
		}

		var response map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode response: %v", err)
		}

		var ignoreDead bool
		if err := json.Unmarshal(response["ignore_dead"], &ignoreDead); err != nil {
			t.Fatalf("decode ignore_dead: %v; response: %s", err, recorder.Body.String())
		}
		if !ignoreDead {
			t.Fatalf("response ignore_dead = false, want true")
		}

		aliveNodeCount, ok := response["alive_node_count"]
		if !ok {
			t.Fatalf("response is missing alive_node_count: %s", recorder.Body.String())
		}
		var count int
		if err := json.Unmarshal(aliveNodeCount, &count); err != nil {
			t.Fatalf("decode alive_node_count: %v", err)
		}
		if count != 0 {
			t.Fatalf("alive_node_count = %d, want 0", count)
		}

		recorder = callIgnoreDead(handler, sourceID.String(), `{"ignore_dead":false}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("POST ignore_dead=false status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
		}

		var stored model.Source
		if err := db.First(&stored, "id = ?", sourceID).Error; err != nil {
			t.Fatalf("read source from database: %v", err)
		}
		if stored.IgnoreDead {
			t.Fatal("database ignore_dead = true after setting it to false")
		}
	})

	t.Run("returns success when alive node count query fails", func(t *testing.T) {
		db := openIgnoreDeadTestDB(t)
		sourceID := createIgnoreDeadTestSource(t, db)
		handler := &SourceHandler{svc: sourcePkg.NewService(db, nil)}

		if err := db.Migrator().DropTable(&model.NodeSource{}); err != nil {
			t.Fatalf("drop node_sources table: %v", err)
		}

		recorder := callIgnoreDead(handler, sourceID.String(), `{"ignore_dead":true}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("POST ignore_dead=true status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
		}

		var response map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if _, ok := response["current_node_count"]; ok {
			t.Fatal("unexpected total after query failure")
		}
		if _, ok := response["alive_node_count"]; ok {
			t.Fatalf("response contains alive_node_count after count query failure: %s", recorder.Body.String())
		}

		var stored model.Source
		if err := db.First(&stored, "id = ?", sourceID).Error; err != nil {
			t.Fatalf("read source from database: %v", err)
		}
		if !stored.IgnoreDead {
			t.Fatal("database ignore_dead = false after successful update")
		}
	})

	t.Run("returns not found for unknown source", func(t *testing.T) {
		db := openIgnoreDeadTestDB(t)
		handler := &SourceHandler{svc: sourcePkg.NewService(db, nil)}

		recorder := callIgnoreDead(handler, uuid.NewString(), `{"ignore_dead":true}`)
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("POST unknown source status = %d, want %d; body: %s", recorder.Code, http.StatusNotFound, recorder.Body.String())
		}
	})

	t.Run("returns bad request when ignore_dead is missing", func(t *testing.T) {
		db := openIgnoreDeadTestDB(t)
		sourceID := createIgnoreDeadTestSource(t, db)
		handler := &SourceHandler{svc: sourcePkg.NewService(db, nil)}

		recorder := callIgnoreDead(handler, sourceID.String(), `{}`)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("POST without ignore_dead status = %d, want %d; body: %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
		}
	})
}

func openIgnoreDeadTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "source-ignore-dead.db")), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite database: %v", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get underlying database: %v", err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
	})

	if err := db.AutoMigrate(&model.Source{}, &model.Node{}, &model.NodeSource{}); err != nil {
		t.Fatalf("auto-migrate test database: %v", err)
	}

	return db
}

func createIgnoreDeadTestSource(t *testing.T, db *gorm.DB) uuid.UUID {
	t.Helper()

	id := uuid.New()
	if err := db.Create(&model.Source{ID: id}).Error; err != nil {
		t.Fatalf("create source: %v", err)
	}
	return id
}

func callIgnoreDead(handler *SourceHandler, sourceID, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/sources/"+sourceID+"/ignore-dead", strings.NewReader(body))
	context.Params = gin.Params{
		{Key: "id", Value: sourceID},
		{Key: "source_id", Value: sourceID},
	}

	parsedID, _ := uuid.Parse(sourceID)
	handler.IgnoreDead(context, openapi_types.UUID(parsedID))
	return recorder
}

func TestSourceWriteCounts(t *testing.T) {
	checkSourceWriteCounts(t, openIgnoreDeadTestDB(t))
}

func checkSourceWriteCounts(t *testing.T, db *gorm.DB) {
	t.Helper()
	h := &SourceHandler{svc: sourcePkg.NewService(db, nil)}
	request := func(name, method, body string, run gin.HandlerFunc, status, alive, total int) uuid.UUID {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(method, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		run(c)
		var got struct {
			ID    uuid.UUID
			Alive *int `json:"alive_node_count"`
			Total *int `json:"current_node_count"`
		}
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.ID == uuid.Nil {
			t.Fatalf("%s: unexpected response status or body (%d)", name, w.Code)
		}
		if got.Alive == nil || got.Total == nil || *got.Alive != alive || *got.Total != total {
			t.Errorf("%s: expected counts %d/%d", name, alive, total)
		}
		return got.ID
	}
	const create = `{"type":"subscribe","content":"https://example.invalid/write-counts"}`
	id := request("create", "POST", create, h.Create, 201, 0, 0)
	for i := 0; i < 2; i++ {
		node := model.Node{ID: uuid.New(), Hash: uuid.NewString(), Server: "example.invalid", Protocol: "http", Raw: "{}", Alive: i == 0}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.NodeSource{NodeID: node.ID, SourceID: id}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if request("dedup", "POST", create, h.Create, 200, 1, 2) != id {
		t.Fatal("duplicate created")
	}
	request("update", "PUT", `{"identifier":"changed"}`, func(c *gin.Context) { h.Update(c, id) }, 200, 1, 2)
	request("toggle", "POST", `{"ignore_dead":true}`, func(c *gin.Context) { h.IgnoreDead(c, id) }, 200, 1, 2)
}
