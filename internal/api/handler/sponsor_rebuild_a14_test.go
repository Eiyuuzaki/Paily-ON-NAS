package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	sponsorPkg "github.com/Eiyuuzaki/paily-on-nas/internal/sponsor"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

func TestA14SponsorRebuildTrigger(t *testing.T) {
	db := g11ContractDB(t, &model.Sponsor{})
	svc := sponsorPkg.NewService(db)
	h := &SponsorHandler{svc: svc}

	rebuildCalls := 0
	h.SetRebuildTrigger(func(context.Context) {
		rebuildCalls++
	})

	w := g11Request(http.MethodPost, `{"name":"created","text":"text","filter_expr":"true","priority":1}`, func(c *gin.Context) {
		h.Create(c)
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want %d: %s", w.Code, http.StatusCreated, w.Body.String())
	}
	if rebuildCalls != 1 {
		t.Fatalf("rebuild calls after create = %d, want 1", rebuildCalls)
	}

	sponsors, _, err := svc.List(context.Background(), 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(sponsors) != 1 {
		t.Fatalf("created sponsors = %d, want 1", len(sponsors))
	}
	id := openapi_types.UUID(sponsors[0].ID)

	w = g11Request(http.MethodPut, `{"name":"updated","text":"updated text","filter_expr":"true","priority":2}`, func(c *gin.Context) {
		h.Update(c, id)
	})
	if w.Code != http.StatusOK {
		t.Fatalf("update status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
	}
	if rebuildCalls != 2 {
		t.Fatalf("rebuild calls after update = %d, want 2", rebuildCalls)
	}

	w = g11Request(http.MethodPost, `{"name":"","text":"text","filter_expr":"true","priority":1}`, func(c *gin.Context) {
		h.Create(c)
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid create status = %d, want %d: %s", w.Code, http.StatusBadRequest, w.Body.String())
	}
	if rebuildCalls != 2 {
		t.Fatalf("rebuild calls after invalid create = %d, want 2", rebuildCalls)
	}

	missingID := openapi_types.UUID(uuid.New())
	w = g11Request(http.MethodPut, `{"name":"missing","text":"text","filter_expr":"true","priority":1}`, func(c *gin.Context) {
		h.Update(c, missingID)
	})
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing update status = %d, want %d: %s", w.Code, http.StatusNotFound, w.Body.String())
	}
	if rebuildCalls != 2 {
		t.Fatalf("rebuild calls after missing update = %d, want 2", rebuildCalls)
	}

	w = g11Request(http.MethodDelete, "", func(c *gin.Context) {
		h.Delete(c, missingID)
	})
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing delete status = %d, want %d: %s", w.Code, http.StatusNotFound, w.Body.String())
	}
	if rebuildCalls != 2 {
		t.Fatalf("rebuild calls after missing delete = %d, want 2", rebuildCalls)
	}

	w = g11Request(http.MethodDelete, "", func(c *gin.Context) {
		h.Delete(c, id)
	})
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, want %d: %s", w.Code, http.StatusNoContent, w.Body.String())
	}
	if rebuildCalls != 3 {
		t.Fatalf("rebuild calls after delete = %d, want 3", rebuildCalls)
	}
}
