package checker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestSubmissionRequiresMeasurements(t *testing.T) {
	node := `"node_id":"` + sampleID + `"`
	const initial = `"initial":{"latency_ms":0}`
	entry := `{` + node + `,` + initial + `}`
	for _, invalid := range []string{`{` + node + `}`, `{` + node + `,"initial":{}}`, entry + `,` + entry, `{` + node + `,` + initial + `,"deep":{"avg_latency_ms":0}}`} {
		w := serveCheck(t, "/results", `{"results":[`+invalid+`]}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("incomplete or duplicate measurement: %d", w.Code)
		}
	}
	req, err := decodeResults([]byte(`{"results":[{` + node + `,` + initial + `,"deep":{"avg_latency_ms":-1,"jitter_ms":-1,"speed_kbps":100,"region":"ZZ"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	r := req.Results[0]
	if r.Initial.LatencyMs != 0 || r.Deep == nil || r.Deep.AvgLatencyMs != -1 || r.Deep.JitterMs != -1 || r.Deep.SpeedKbps == nil || *r.Deep.SpeedKbps != 100 || r.Deep.Region == nil || *r.Deep.Region != "ZZ" {
		t.Fatal("explicit zero, missing measurement, or optional evidence lost")
	}
}

func TestFailedSubmissionCanRetryIdenticalBody(t *testing.T) {
	body := `{"results":[{"node_id":"` + sampleID + `","initial":{"latency_ms":27}}]}`
	failed := []dbtest.Step{
		{SQL: "nodes", Columns: "id", Rows: []dbtest.Row{{sampleID}}},
		{SQL: "BEGIN", Write: true},
		{SQL: "nodes", Columns: "id", Rows: []dbtest.Row{{sampleID}}, Check: func(sql string) {
			if !strings.Contains(strings.ToUpper(sql), "FOR KEY SHARE") {
				t.Fatalf("persistRound did not lock nodes with KEY SHARE: %s", sql)
			}
		}},
		{SQL: "checker_runs", Write: true},
		{SQL: "node_initial_checks", Err: dbtest.ErrRead}, {SQL: "ROLLBACK", Write: true},
	}
	h := NewHandler(dbtest.Open(t, append(failed, failed...)...), nil, nil, nil, nil, nil)
	for range 2 {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/results", strings.NewReader(body))
		h.PostResults(c)
		if w.Code != 500 || strings.Contains(w.Body.String(), dbtest.ErrRead.Error()) {
			t.Fatalf("failed submission acknowledged: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestPersistNodeIDsAndFilterPersistChecks(t *testing.T) {
	id1 := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	id2 := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	id3 := uuid.MustParse("00000000-0000-0000-0000-000000000003")

	initial := []model.NodeInitialCheck{
		{NodeID: id3},
		{NodeID: id1},
	}
	deep := []model.NodeDeepCheck{
		{NodeID: id2},
		{NodeID: id3},
	}

	ids := persistNodeIDs(initial, deep)
	if len(ids) != 3 || ids[0] != id1 || ids[1] != id2 || ids[2] != id3 {
		t.Fatalf("unexpected distinct sorted ids: %#v", ids)
	}

	known := map[uuid.UUID]struct{}{id1: {}}
	keptInitial, keptDeep := filterPersistChecks(initial, deep, known)
	if len(keptInitial) != 1 || keptInitial[0].NodeID != id1 {
		t.Fatalf("deleted initial node was not filtered: %#v", keptInitial)
	}
	if len(keptDeep) != 0 {
		t.Fatalf("deleted deep node was not filtered: %#v", keptDeep)
	}
}
