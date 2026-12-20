package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	nodePkg "github.com/Eiyuuzaki/paily-on-nas/internal/node"
	sponsorPkg "github.com/Eiyuuzaki/paily-on-nas/internal/sponsor"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"gorm.io/gorm"
)

func g11ContractDB(t *testing.T, models ...any) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(models...); err != nil {
		t.Fatal(err)
	}
	return db
}

func g11Request(method, body string, call func(*gin.Context)) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, "/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	call(c)
	c.Writer.WriteHeaderNow()
	return w
}

func g11Error(t *testing.T, w *httptest.ResponseRecorder, status int) string {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status = %d, want %d: %s", w.Code, status, w.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 1 || body["error"] == "" {
		t.Fatalf("expected error envelope, got %s", w.Body.String())
	}
	return body["error"]
}

func g11EmptyList(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var body struct {
		Data       []json.RawMessage `json:"data"`
		Pagination struct {
			Total int64 `json:"total"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data == nil || len(body.Data) != 0 || body.Pagination.Total != 0 {
		t.Fatalf("expected empty list, got %s", w.Body.String())
	}
}

func TestG11SponsorUpdateValidation(t *testing.T) {
	db := g11ContractDB(t, &model.Sponsor{})
	svc := sponsorPkg.NewService(db)
	sp, err := svc.Create(context.Background(), "existing", "text", "true", 0)
	if err != nil {
		t.Fatal(err)
	}
	h := &SponsorHandler{svc: svc}
	for _, tc := range []struct {
		name, body, wantPrefix string
	}{
		{"invalid filter", `{"filter_expr":"("}`, "invalid sponsor input: invalid filter_expr:"},
		{"empty name", `{"name":""}`, "invalid sponsor input: name must not be empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := g11Request(http.MethodPut, tc.body, func(c *gin.Context) {
				h.Update(c, openapi_types.UUID(sp.ID))
			})
			if msg := g11Error(t, w, http.StatusBadRequest); !strings.HasPrefix(msg, tc.wantPrefix) {
				t.Fatalf("error = %q, want prefix %q", msg, tc.wantPrefix)
			}
		})
	}
}

func TestG11SponsorDeleteContract(t *testing.T) {
	db := g11ContractDB(t, &model.Sponsor{})
	svc := sponsorPkg.NewService(db)
	h := &SponsorHandler{svc: svc}
	sp, err := svc.Create(context.Background(), "existing", "text", "true", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		id     uuid.UUID
		status int
	}{
		{"missing", uuid.New(), http.StatusNotFound},
		{"existing", sp.ID, http.StatusNoContent},
		{"second delete", sp.ID, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := g11Request(http.MethodDelete, "", func(c *gin.Context) {
				h.Delete(c, openapi_types.UUID(tc.id))
			})
			if tc.status == http.StatusNotFound {
				if msg := g11Error(t, w, tc.status); msg != "sponsor not found" {
					t.Fatalf("error = %q", msg)
				}
			} else if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
				t.Fatalf("expected empty 204, got %d: %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestG11NodeHistoryParentContract(t *testing.T) {
	db := g11ContractDB(t, &model.Node{}, &model.NodeInitialCheck{}, &model.NodeDeepCheck{})
	existing := model.Node{ID: uuid.New(), Hash: "g11-node"}
	if err := db.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}
	h := &NodeHandler{svc: nodePkg.NewService(db)}
	for _, tc := range []struct {
		name string
		call func(*gin.Context, openapi_types.UUID)
	}{
		{"initial", func(c *gin.Context, id openapi_types.UUID) {
			h.GetInitialChecks(c, id, api.NodeGetInitialChecksParams{})
		}},
		{"deep", func(c *gin.Context, id openapi_types.UUID) {
			h.GetDeepChecks(c, id, api.NodeGetDeepChecksParams{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := g11Request(http.MethodGet, "", func(c *gin.Context) {
				tc.call(c, openapi_types.UUID(uuid.New()))
			})
			if msg := g11Error(t, w, http.StatusNotFound); msg != "node not found" {
				t.Fatalf("error = %q", msg)
			}
			w = g11Request(http.MethodGet, "", func(c *gin.Context) {
				tc.call(c, openapi_types.UUID(existing.ID))
			})
			g11EmptyList(t, w)
		})
	}
}

func TestG11SourceNodesParentContract(t *testing.T) {
	db := g11ContractDB(t, &model.Source{}, &model.Node{})
	if err := db.Exec("CREATE TABLE IF NOT EXISTS node_sources (node_id TEXT, source_id TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	existing := model.Source{ID: uuid.New()}
	if err := db.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}
	h := &SearchHandler{db: db}
	w := g11Request(http.MethodGet, "", func(c *gin.Context) {
		h.SourceGetNodes(c, openapi_types.UUID(uuid.New()), api.SourceGetNodesParams{})
	})
	if msg := g11Error(t, w, http.StatusNotFound); msg != "source not found" {
		t.Fatalf("error = %q", msg)
	}
	w = g11Request(http.MethodGet, "", func(c *gin.Context) {
		h.SourceGetNodes(c, openapi_types.UUID(existing.ID), api.SourceGetNodesParams{})
	})
	g11EmptyList(t, w)
}

func TestG11CFMissingAccountContract(t *testing.T) {
	db := g11ContractDB(t, &model.CFAccount{})
	h := &CFHandler{db: db}
	for _, tc := range []struct {
		name string
		call gin.HandlerFunc
	}{
		{"token status", h.TokenStatus},
		{"account usage", h.AccountUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := g11Request(http.MethodGet, "", func(c *gin.Context) {
				c.Params = gin.Params{{Key: "id", Value: uuid.NewString()}}
				tc.call(c)
			})
			if msg := g11Error(t, w, http.StatusNotFound); msg != "account not found" {
				t.Fatalf("error = %q", msg)
			}
		})
	}
}

func TestG11SponsorListOrder(t *testing.T) {
	db := g11ContractDB(t, &model.Sponsor{})
	ids := []uuid.UUID{
		uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		uuid.MustParse("22222222-2222-2222-2222-222222222222"),
		uuid.MustParse("33333333-3333-3333-3333-333333333333"),
		uuid.MustParse("00000000-0000-0000-0000-000000000001"),
	}
	for _, i := range []int{2, 1, 0, 3} {
		priority := 5
		if i == 3 {
			priority = 6
		}
		sp := model.Sponsor{ID: ids[i], Name: ids[i].String(), FilterExpr: "true", Priority: priority}
		if err := db.Create(&sp).Error; err != nil {
			t.Fatal(err)
		}
	}
	svc := sponsorPkg.NewService(db)
	for repeat := 0; repeat < 2; repeat++ {
		seen := make(map[uuid.UUID]bool)
		for i, want := range ids {
			rows, total, err := svc.List(context.Background(), i+1, 1)
			if err != nil {
				t.Fatal(err)
			}
			if total != int64(len(ids)) || len(rows) != 1 {
				t.Fatalf("page %d: total=%d rows=%d", i+1, total, len(rows))
			}
			if rows[0].ID != want || seen[rows[0].ID] {
				t.Fatalf("page %d: got %s, want %s (seen=%v)", i+1, rows[0].ID, want, seen)
			}
			seen[rows[0].ID] = true
		}
	}
}
