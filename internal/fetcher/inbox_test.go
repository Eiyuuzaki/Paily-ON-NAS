package fetcher

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

func TestPostResultsPersistsToInbox(t *testing.T) {
	gin.SetMode(gin.TestMode)

	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "LOCK TABLE fetch_inbox", Write: true},
		dbtest.Step{SQL: "count(*)", Columns: "count last_position", Rows: []dbtest.Row{{int64(0), int64(0)}}},
		dbtest.Step{SQL: "content_hash", Columns: "id content_hash", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: "dedupe_key IN", Columns: "id dedupe_key processed_at created_at", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: `INSERT INTO "fetch_inbox"`, Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)
	h := NewHandler(nil, nil, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	body := fetchResultsBody(uuid.New())
	w := postFetchResults(t, r, body)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"processed":1`) {
		t.Fatalf("body should report the persisted count: %s", w.Body.String())
	}
}

// A pending row with the same dedupe key causes the second request to skip
// insertion and report zero newly processed results.
func TestPostResultsDoesNotInsertDuplicatePendingPayload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pendingID := uuid.New()
	body := fetchResultsBody(uuid.New())
	key := dedupeKeyForBody(t, body)

	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "LOCK TABLE fetch_inbox", Write: true},
		dbtest.Step{SQL: "count(*)", Columns: "count last_position", Rows: []dbtest.Row{{int64(0), int64(0)}}},
		dbtest.Step{SQL: "content_hash", Columns: "id content_hash", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: "dedupe_key IN", Columns: "id dedupe_key processed_at created_at", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: `INSERT INTO "fetch_inbox"`, Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},

		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "LOCK TABLE fetch_inbox", Write: true},
		dbtest.Step{SQL: "count(*)", Columns: "count last_position", Rows: []dbtest.Row{{int64(0), int64(0)}}},
		dbtest.Step{SQL: "content_hash", Columns: "id content_hash", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: "dedupe_key IN", Columns: "id dedupe_key processed_at created_at", Rows: []dbtest.Row{{pendingID.String(), key, nil, time.Now()}}},
		// F03: pending duplicate checks for an intervening same-source row.
		dbtest.Step{SQL: "max(queue_position)", Columns: "source_id max_pos", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)
	h := NewHandler(nil, nil, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	first := postFetchResults(t, r, body)
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), `"processed":1`) {
		t.Fatalf("first POST: status=%d body=%s; want processed=1", first.Code, first.Body.String())
	}

	second := postFetchResults(t, r, body)
	if second.Code != http.StatusOK || !strings.Contains(second.Body.String(), `"processed":0`) {
		t.Fatalf("duplicate POST: status=%d body=%s; want processed=0", second.Code, second.Body.String())
	}
}

// F1-10: a whole-batch retry arriving shortly after processing finds the
// processed row's tombstone and is discarded instead of double-ingesting.
func TestPostResultsDiscardsRetryOfRecentlyProcessedPayload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	existingID := uuid.New()
	body := fetchResultsBody(uuid.New())
	key := dedupeKeyForBody(t, body)

	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "LOCK TABLE fetch_inbox", Write: true},
		dbtest.Step{SQL: "count(*)", Columns: "count last_position", Rows: []dbtest.Row{{int64(0), int64(0)}}},
		dbtest.Step{SQL: "content_hash", Columns: "id content_hash", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: "dedupe_key IN", Columns: "id dedupe_key processed_at created_at", Rows: []dbtest.Row{{existingID.String(), key, time.Now(), time.Now()}}},
		// No intervening processed row for the source: still a retry.
		dbtest.Step{SQL: "count(*)", Columns: "count", Rows: []dbtest.Row{{int64(0)}}},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)
	h := NewHandler(nil, nil, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	w := postFetchResults(t, r, body)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":0`) {
		t.Fatalf("retry POST: status=%d body=%s; want processed=0", w.Code, w.Body.String())
	}
}

// F1-10: once the tombstone outlives the retry window, admission retires
// it and admits a later legitimate fetch with the identical payload.
func TestPostResultsAcceptsIdenticalPayloadAfterTombstoneWindow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	existingID := uuid.New()
	body := fetchResultsBody(uuid.New())
	key := dedupeKeyForBody(t, body)

	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "LOCK TABLE fetch_inbox", Write: true},
		dbtest.Step{SQL: "count(*)", Columns: "count last_position", Rows: []dbtest.Row{{int64(0), int64(0)}}},
		dbtest.Step{SQL: "content_hash", Columns: "id content_hash", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: "dedupe_key IN", Columns: "id dedupe_key processed_at created_at", Rows: []dbtest.Row{{existingID.String(), key, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)}}},
		dbtest.Step{
			SQL:   `UPDATE "fetch_inbox"`,
			Write: true,
			Check: func(sql string) {
				if !strings.Contains(sql, "dedupe_key") {
					t.Fatalf("tombstone retirement must update dedupe_key: %q", sql)
				}
			},
		},
		dbtest.Step{SQL: `INSERT INTO "fetch_inbox"`, Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)
	h := NewHandler(nil, nil, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	w := postFetchResults(t, r, body)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":1`) {
		t.Fatalf("POST after tombstone window: status=%d body=%s; want processed=1", w.Code, w.Body.String())
	}
}

// Verify C-M3: a full inbox commits a partial admission response with
// explicit processed and deferred counts.
func TestPostResultsInboxFullReturns503(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "LOCK TABLE fetch_inbox", Write: true},
		dbtest.Step{SQL: "count(*)", Columns: "count last_position", Rows: []dbtest.Row{{int64(inboxPendingLimit), int64(0)}}},
		dbtest.Step{SQL: "dedupe_key IN", Columns: "id dedupe_key processed_at created_at", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)
	h := NewHandler(source.NewService(db, source.NoopCleanup{}), NoopUpsert{}, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)
	w := postFetchResults(t, r, fetchResultsBody(uuid.New()))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s, want 503", w.Code, w.Body.String())
	}
	for _, want := range []string{`"processed":0`, `"deferred":1`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("body=%s, want it to contain %s", w.Body.String(), want)
		}
	}
}

// Verify C-M3: partial admission reports accepted and deferred results and
// wakes the inbox worker after admitting a result.
func TestPostResultsPartialAdmissionReportsCountsAndSignalsInbox(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "LOCK TABLE fetch_inbox", Write: true},
		dbtest.Step{SQL: "count(*)", Columns: "count last_position", Rows: []dbtest.Row{{int64(inboxPendingLimit - 1), int64(0)}}},
		dbtest.Step{SQL: "content_hash", Columns: "id content_hash", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: "dedupe_key IN", Columns: "id dedupe_key processed_at created_at", Rows: []dbtest.Row{}},
		dbtest.Step{SQL: `INSERT INTO "fetch_inbox"`, Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)
	h := NewHandler(source.NewService(db, source.NoopCleanup{}), NoopUpsert{}, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	sourceID1 := uuid.New()
	sourceID2 := uuid.New()
	body := `{"results":[{"source_id":"` + sourceID1.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"node-1.invalid","port":443}]},{"source_id":"` + sourceID2.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"node-2.invalid","port":443}]}]}`
	w := postFetchResults(t, r, body)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s, want 503", w.Code, w.Body.String())
	}
	for _, want := range []string{`"processed":1`, `"deferred":1`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("body=%s, want it to contain %s", w.Body.String(), want)
		}
	}
	if got := len(h.inboxWake); got != 1 {
		t.Fatalf("inbox wake length=%d, want 1", got)
	}
}

// Verify C-L8: a retryable usage update failure leaves the inbox row eligible
// for retry and preserves the original database error.
func TestProcessInboxNextUsageFailureRetries(t *testing.T) {
	sourceID := uuid.New()
	rowID := uuid.New()
	now := time.Now()
	nodeCount := 0
	payload, err := json.Marshal(api.FetchResult{
		SourceId:  openapi_types.UUID(sourceID),
		Success:   true,
		NodeCount: &nodeCount,
		UsageInfo: &api.UsageInfo{Upload: 7, Download: 10, Total: 0, Expire: 0},
	})
	if err != nil {
		t.Fatal(err)
	}

	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "fetch_inbox",
			Columns: "id created_at payload attempts last_error next_attempt_at processed_at",
			Rows:    []dbtest.Row{{rowID.String(), now, payload, 0, "", now, nil}},
		},
		dbtest.Step{SQL: `UPDATE "fetch_inbox"`, Write: true},
		dbtest.Step{SQL: `UPDATE "fetch_inbox"`, Write: true},
		// F01: processOne loads the admission content version first.
		dbtest.Step{SQL: "content_hash", Columns: "content_hash", Rows: []dbtest.Row{{"hash-a"}}},
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "sources", Columns: "id content_hash", Rows: []dbtest.Row{{sourceID.String(), "hash-a"}}},
		dbtest.Step{SQL: `INSERT INTO "source_fetch_histories"`},
		dbtest.Step{SQL: "COMMIT", Write: true},
		dbtest.Step{SQL: `UPDATE "fetch_inbox"`, Write: true},
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "sources",
			Columns: "content_hash usage_epoch upload download total expire",
			Rows:    []dbtest.Row{{"hash-a", "hash-a", int64(3), int64(1), int64(1000), int64(0)}},
		},
		dbtest.Step{SQL: "source_traffic_daily", Err: dbtest.ErrRead},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
		dbtest.Step{SQL: `UPDATE "fetch_inbox" SET "attempts"`, Write: true},
	)
	h := NewHandler(source.NewService(db, source.NoopCleanup{}), NoopUpsert{}, nil, nil, db)

	more, err := h.processInboxNext(context.Background())
	if !more {
		t.Fatal("processInboxNext returned more=false, want true")
	}
	if err == nil {
		t.Fatal("processInboxNext returned nil error")
	}
	if !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("error=%v, want errors.Is(..., dbtest.ErrRead)", err)
	}
	if !strings.Contains(err.Error(), "update usage") {
		t.Fatalf("error=%v, want it to contain %q", err, "update usage")
	}
}

// Verify C-L8: invalid usage is handled as a non-retryable result for a
// non-subscribe source.
func TestProcessOneInvalidUsageIsNonRetryable(t *testing.T) {
	sourceID := uuid.New()
	rowID := uuid.New()
	now := time.Now()
	nodeCount := 0
	result := api.FetchResult{
		SourceId:  openapi_types.UUID(sourceID),
		Success:   true,
		NodeCount: &nodeCount,
		UsageInfo: &api.UsageInfo{Upload: -1, Download: 10, Total: 0, Expire: 0},
	}

	db := dbtest.Open(t,
		// F01: processOne loads the admission content version first.
		dbtest.Step{SQL: "content_hash", Columns: "content_hash", Rows: []dbtest.Row{{"hash-a"}}},
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "sources", Columns: "id content_hash", Rows: []dbtest.Row{{sourceID.String(), "hash-a"}}},
		dbtest.Step{SQL: `INSERT INTO "source_fetch_histories"`},
		dbtest.Step{SQL: "COMMIT", Write: true},
		dbtest.Step{
			SQL:     "sources",
			Columns: "id type status ignore_dead created_at",
			Rows:    []dbtest.Row{{sourceID.String(), "node", "active", false, now}},
		},
	)
	h := NewHandler(source.NewService(db, source.NoopCleanup{}), NoopUpsert{}, nil, nil, db)

	if err := h.processOne(context.Background(), rowID, "", result); err != nil {
		t.Fatalf("processOne returned error: %v", err)
	}
}

func fetchResultsBody(sourceID uuid.UUID) string {
	return `{"results":[{"source_id":"` + sourceID.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"node.invalid","port":443}]}]}`
}

func dedupeKeyForBody(t *testing.T, body string) string {
	t.Helper()
	var req api.FetchResultsRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(req.Results[0])
	if err != nil {
		t.Fatal(err)
	}
	return inboxDedupeKey(payload)
}

func postFetchResults(t *testing.T, r *gin.Engine, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/results", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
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
		dbtest.Step{SQL: `UPDATE "fetch_inbox"`, Write: true, Check: func(sql string) {
			if !strings.Contains(sql, "processing_owner") {
				t.Fatalf("terminal update must fence on processing_owner: %s", sql)
			}
		}},
	)
	h := NewHandler(nil, nil, nil, nil, db)
	more, err := h.processInboxNext(context.Background())
	// R11: the row is terminally consumed, so no error is returned —
	// returning it would stop the worker draining until the next tick.
	if !more || err != nil {
		t.Fatalf("bad payload should be consumed without error: more=%v err=%v", more, err)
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
	if _, ok := updates["dedupe_key"]; ok {
		t.Fatal("processed updates must retain dedupe_key as a tombstone (F1-10)")
	}
}

func TestProcessInboxNextBadPayloadUpdateFailureIsReturned(t *testing.T) {
	rowID := uuid.New()
	now := time.Now()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "fetch_inbox", Columns: "id created_at payload attempts last_error next_attempt_at processed_at",
			Rows: []dbtest.Row{{rowID.String(), now, []byte("not-json"), 0, "", now, nil}}},
		dbtest.Step{SQL: `UPDATE "fetch_inbox"`, Write: true},
		dbtest.Step{SQL: `UPDATE "fetch_inbox"`, Write: true, Err: dbtest.ErrRead},
	)
	h := NewHandler(nil, nil, nil, nil, db)
	more, err := h.processInboxNext(context.Background())
	if !more || err == nil {
		t.Fatalf("failed processed update should be returned: more=%v err=%v", more, err)
	}
}

type inboxTestRebuildTrigger struct {
	calls int
}

func (r *inboxTestRebuildTrigger) TriggerRebuild(context.Context) {
	r.calls++
}

// A consumer whose claim was lost (or whose row was already completed) gets a
// zero-row owner-fenced CAS, returns success, and never triggers a rebuild.
func TestProcessInboxNextAlreadyProcessedRaceDoesNotRebuild(t *testing.T) {
	rowID := uuid.New()
	now := time.Now()
	rebuild := &inboxTestRebuildTrigger{}
	db := dbtest.Open(t,
		dbtest.Step{SQL: "fetch_inbox", Columns: "id created_at payload attempts last_error next_attempt_at processed_at",
			Rows: []dbtest.Row{{rowID.String(), now, []byte("not-json"), 0, "", now, nil}}},
		dbtest.Step{SQL: `UPDATE "fetch_inbox"`, Write: true},
		dbtest.Step{SQL: `UPDATE "fetch_inbox"`, Write: true, NoMatch: true, Check: func(sql string) {
			if !strings.Contains(sql, "processing_owner") {
				t.Fatalf("completion CAS must match processing_owner: %s", sql)
			}
		}},
		dbtest.Step{SQL: "fetch_inbox", Columns: "id created_at payload attempts last_error next_attempt_at processed_at", Rows: []dbtest.Row{}},
	)
	h := NewHandler(nil, nil, rebuild, nil, db)

	more, err := h.processInboxNext(context.Background())
	if !more || err != nil {
		t.Fatalf("stale consumer should return success after zero-row update: more=%v err=%v", more, err)
	}
	if rebuild.calls != 0 {
		t.Fatalf("stale consumer triggered rebuild %d times, want 0", rebuild.calls)
	}

	more, err = h.processInboxNext(context.Background())
	if more || err != nil {
		t.Fatalf("processed inbox lookup: more=%v err=%v, want empty success", more, err)
	}
	if rebuild.calls != 0 {
		t.Fatalf("empty inbox lookup triggered rebuild %d times, want 0", rebuild.calls)
	}
}

func TestInboxDedupeKeyIsStableForSamePayload(t *testing.T) {
	payload := []byte(`{"source_id":"example","nodes":[]}`)
	if got, want := inboxDedupeKey(payload), inboxDedupeKey(payload); got != want {
		t.Fatalf("dedupe key changed for identical payload: got %q, want %q", got, want)
	}
	if got := inboxDedupeKey([]byte(`{"source_id":"example","nodes":[1]}`)); got == inboxDedupeKey(payload) {
		t.Fatal("different payloads produced the same dedupe key")
	}
}
