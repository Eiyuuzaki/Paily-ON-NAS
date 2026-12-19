package fetcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestPostResultsPersistsToInbox(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := dbtest.Open(t, dbtest.Step{SQL: `INSERT INTO "fetch_inbox"`, Write: true})
	h := NewHandler(nil, nil, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	src := uuid.New()
	body := `{"results":[{"source_id":"` + src.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"example.com","port":443}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/results", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"processed":1`) {
		t.Fatalf("body should report the persisted count: %s", w.Body.String())
	}
}

// F03: an omitted NodeCount is derived from the node list, never recorded as
// zero nodes for a successful fetch.
func TestNodeCountOfDerivesFromNodes(t *testing.T) {
	n := 3
	one := api.FetchResult{NodeCount: &n}
	if got := nodeCountOf(one); got != 3 {
		t.Fatalf("nodeCountOf with explicit count = %d, want 3", got)
	}
	nodes := []map[string]interface{}{{"a": 1}, {"b": 2}}
	two := api.FetchResult{Nodes: &nodes}
	if got := nodeCountOf(two); got != 2 {
		t.Fatalf("nodeCountOf without count = %d, want 2 (len of nodes)", got)
	}
}

func TestProcessInboxNextEmpty(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{SQL: "fetch_inbox", Columns: "id created_at payload attempts last_error next_attempt_at processed_at", Rows: []dbtest.Row{}})
	h := NewHandler(nil, nil, nil, nil, db)
	more, err := h.processInboxNext(context.Background())
	if err != nil || more {
		t.Fatalf("empty inbox: more=%v err=%v", more, err)
	}
}

func TestProcessInboxNextBadPayloadMarksProcessed(t *testing.T) {
	rowID := uuid.New()
	now := time.Now()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "fetch_inbox", Columns: "id created_at payload attempts last_error next_attempt_at processed_at",
			Rows: []dbtest.Row{{rowID.String(), now, []byte("not-json"), 0, "", now, nil}}},
		dbtest.Step{SQL: `UPDATE "fetch_inbox"`, Write: true},
	)
	h := NewHandler(nil, nil, nil, nil, db)
	more, err := h.processInboxNext(context.Background())
	if !more || err == nil {
		t.Fatalf("bad payload should be consumed with its decode error: more=%v err=%v", more, err)
	}
}

func TestProcessedInboxUpdateUsesNonNilEmptyPayload(t *testing.T) {
	updates := inboxProcessedUpdates(time.Now())
	payload, ok := updates["payload"].([]byte)
	if !ok {
		t.Fatalf("processed inbox payload has type %T, want []byte", updates["payload"])
	}
	if payload == nil {
		t.Fatal("processed inbox payload must not be nil")
	}
	if len(payload) != 0 {
		t.Fatalf("processed inbox payload length=%d, want 0", len(payload))
	}
}

func TestProcessInboxNextBadPayloadUpdateFailureIsReturned(t *testing.T) {
	rowID := uuid.New()
	now := time.Now()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "fetch_inbox", Columns: "id created_at payload attempts last_error next_attempt_at processed_at",
			Rows: []dbtest.Row{{rowID.String(), now, []byte("not-json"), 0, "", now, nil}}},
		dbtest.Step{SQL: `UPDATE "fetch_inbox" SET "last_error"=$1,"payload"=$2,"processed_at"=$3 WHERE id = $4`, Write: true},
	)
	h := NewHandler(nil, nil, nil, nil, db)
	more, err := h.processInboxNext(context.Background())
	if !more || err == nil {
		t.Fatalf("failed processed update should be returned: more=%v err=%v", more, err)
	}
}
