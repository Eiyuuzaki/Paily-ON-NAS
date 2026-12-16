package checker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/gin-gonic/gin"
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
		{SQL: "BEGIN", Write: true}, {SQL: "checker_runs", Write: true},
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
