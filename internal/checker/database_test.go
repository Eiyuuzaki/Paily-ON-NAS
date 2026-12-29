package checker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

var sampleID = uuid.NewString()

func serveCheck(t *testing.T, path, body string, steps ...dbtest.Step) *httptest.ResponseRecorder {
	t.Helper()
	h := NewHandler(dbtest.Open(t, steps...), nil, nil, nil, nil, nil)
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	switch c.Request.URL.Path {
	case "/pending":
		h.UrgentPending(c)
	case "/urgent":
		h.UrgentEnqueue(c)
	case "/nodes":
		if c.Query("run_id") != "" {
			c.Request.Header.Set("X-Check-Run-Id", sampleID)
		}
		if c.Query("mode") == "urgent" {
			c.Request.Header.Set("X-Check-Run-Id", sampleID)
			c.Request.Header.Set("X-Check-Lease-Minutes", "45")
		}
		h.GetNodes(c)
	case "/results":
		c.Request.Header.Set("X-Check-Run-Id", sampleID)
		h.PostResults(c)
	default:
		t.Fatal("unknown route")
	}
	return w
}

func TestFailedCheckReadsNeverReportSuccessOrConsumeWork(t *testing.T) {
	fail := func(sql string) dbtest.Step { return dbtest.Step{SQL: sql, Err: dbtest.ErrRead} }
	begin := dbtest.Step{SQL: "BEGIN", Write: true}
	lock := dbtest.Step{SQL: "pg_advisory_xact_lock", Write: true}
	rollback := dbtest.Step{SQL: "ROLLBACK", Write: true}
	held := dbtest.Step{SQL: "urgent_checks", Columns: "node_id", Rows: []dbtest.Row{{sampleID}}}
	// Enqueue prunes unleased rows whose node retired (pruneRetired).
	// Claim's retry path no longer deletes held rows: they stay as lease
	// tombstones until AcknowledgeRun or lease expiry (reaudit5 L3).
	dropDead := dbtest.Step{SQL: "DELETE FROM urgent_checks", Write: true}
	settings := dbtest.Step{SQL: "configs", Columns: "key value"}
	nodes := dbtest.Step{SQL: "WITH eg AS", Columns: "id", Rows: []dbtest.Row{{sampleID}}}
	fresh := dbtest.Step{SQL: "node_deep_checks", Columns: "node_id"}
	count := dbtest.Step{SQL: "SELECT n.id FROM nodes", Columns: "id"}
	enqueue := `{"node_ids":["` + sampleID + `"]}`
	for _, tc := range []struct {
		name, path, body string
		steps            []dbtest.Step
	}{
		{"pending", "/pending", "", []dbtest.Step{fail("urgent_checks")}},
		{"empty enqueue", "/urgent", `{}`, []dbtest.Step{begin, lock, dropDead, fail("urgent_checks"), rollback}},
		{"quota lookup", "/urgent", enqueue, []dbtest.Step{fail("SELECT n.id FROM nodes")}},
		{"queue prune", "/urgent", enqueue, []dbtest.Step{count, begin, lock, {SQL: "DELETE FROM urgent_checks", Write: true, Err: dbtest.ErrRead}, rollback}},
		{"queue merge", "/urgent", enqueue, []dbtest.Step{count, begin, lock, dropDead, {SQL: "nodes", Columns: "id"}, fail("urgent_checks"), rollback}},
		{"urgent queue", "/nodes?mode=urgent", "", []dbtest.Step{begin, lock, fail("urgent_checks"), rollback}},
		{"urgent nodes", "/nodes?mode=urgent", "", []dbtest.Step{begin, lock, held, fail("nodes"), rollback}},
		{"settings", "/nodes", "", []dbtest.Step{fail("configs")}},
		{"rotation", "/nodes", "", []dbtest.Step{settings, fail("WITH eg AS")}},
		{"speed history", "/nodes", "", []dbtest.Step{settings, nodes, fail("node_deep_checks")}},
		{"ranking", "/nodes", "", []dbtest.Step{settings, nodes, fresh, fail("ranked AS")}},
		{"run id", "/results", `{"results":[{"node_id":"` + sampleID + `","initial":{"latency_ms":1}}]}`, []dbtest.Step{fail("checker_runs")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := serveCheck(t, tc.path, tc.body, tc.steps...)
			var response map[string]string
			if w.Code != http.StatusInternalServerError || json.Unmarshal(w.Body.Bytes(), &response) != nil ||
				response["error"] == "" || strings.Contains(w.Body.String(), dbtest.ErrRead.Error()) {
				t.Fatalf("expected a sanitized server error, got %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestEmptyAndPopulatedQueues(t *testing.T) {
	for _, n := range []int64{0, 1} {
		w := serveCheck(t, "/pending", "", dbtest.Step{SQL: "urgent_checks", Columns: "count", Rows: []dbtest.Row{{n}}})
		var body struct {
			Pending *int64 `json:"pending"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Pending == nil || *body.Pending != n {
			t.Fatal("incorrect available count")
		}
	}
	w := serveCheck(t, "/nodes?mode=urgent", "", dbtest.Step{SQL: "BEGIN", Write: true}, dbtest.Step{SQL: "pg_advisory_xact_lock", Write: true}, dbtest.Step{SQL: "urgent_checks", Columns: "node_id", Rows: []dbtest.Row{{sampleID}}}, dbtest.Step{SQL: "nodes", Columns: "id", Rows: []dbtest.Row{{sampleID}}}, dbtest.Step{SQL: "COMMIT", Write: true})
	if w.Code != 200 || !strings.Contains(w.Body.String(), sampleID) || w.Header().Get("X-Check-Run-Id") != sampleID {
		t.Fatal("retry lost lease or node")
	}
}

func TestSuccessfulEmptyRankingPreservesFirstRound(t *testing.T) {
	// Bound delivery (run_id) so the retest claim INSERT below is expected;
	// unbound deliveries record no claim (F05).
	steps := []dbtest.Step{
		{SQL: "configs", Columns: "key value"},
		{SQL: "WITH eg AS", Columns: "id", Rows: []dbtest.Row{{sampleID}}},
		{SQL: "node_deep_checks", Columns: "node_id"},
		{SQL: "ranked AS", Columns: "id"},
	}
	steps = append(steps, pruneSteps("")...)
	steps = append(steps, dbtest.Step{SQL: "INSERT INTO configs", Write: true})
	w := serveCheck(t, "/nodes?run_id=1", "", steps...)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"needs_speed":true`) {
		t.Fatalf("first round: %d %s", w.Code, w.Body.String())
	}
}

func TestUnpersistedDeadVerdictCannotTriggerSourceCleanup(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "FOR UPDATE",
			Columns: "id",
			Rows:    []dbtest.Row{{sampleID}},
		},
		dbtest.Step{
			SQL:     "FROM node_initial_checks",
			Columns: "node_id ok_count bad_count",
			Rows:    []dbtest.Row{{sampleID, int64(0), int64(2)}},
		},
		dbtest.Step{SQL: "UPDATE", Write: true, Err: dbtest.ErrRead},
	)
	h := &Handler{db: db}
	if ids, err := h.batchAliveDecision(context.Background(), []uuid.UUID{uuid.MustParse(sampleID)}, uuid.New(), 60, 24); err == nil || len(ids) != 0 {
		t.Fatal("failed verdict write returned a dead source candidate")
	}
}
