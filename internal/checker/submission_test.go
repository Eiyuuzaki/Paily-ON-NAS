package checker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// P2-2: the canonical hash is order-insensitive but content-sensitive.
func TestResultsHashCanonicalizesSubmittedContent(t *testing.T) {
	const id1 = "00000000-0000-0000-0000-000000000001"
	const id2 = "00000000-0000-0000-0000-000000000002"
	decode := func(body string) []api.CheckResult {
		t.Helper()
		req, err := decodeResults([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		return req.Results
	}

	first := decode(`{"results":[
		{"node_id":"` + id1 + `","initial":{"latency_ms":10}},
		{"node_id":"` + id2 + `","initial":{"latency_ms":20}}
	]}`)
	shuffled := decode(`{"results":[
		{"node_id":"` + id2 + `","initial":{"latency_ms":20}},
		{"node_id":"` + id1 + `","initial":{"latency_ms":10}}
	]}`)
	if resultsHash(first) != resultsHash(shuffled) {
		t.Fatal("result order changed the hash")
	}

	changedLatency := decode(`{"results":[
		{"node_id":"` + id1 + `","initial":{"latency_ms":11}},
		{"node_id":"` + id2 + `","initial":{"latency_ms":20}}
	]}`)
	if resultsHash(first) == resultsHash(changedLatency) {
		t.Fatal("latency change did not change the hash")
	}

	changedNode := decode(`{"results":[
		{"node_id":"00000000-0000-0000-0000-000000000003","initial":{"latency_ms":10}},
		{"node_id":"` + id2 + `","initial":{"latency_ms":20}}
	]}`)
	if resultsHash(first) == resultsHash(changedNode) {
		t.Fatal("node id change did not change the hash")
	}

	withoutDeep := decode(`{"results":[{"node_id":"` + id1 + `","initial":{"latency_ms":10}}]}`)
	withDeep := decode(`{"results":[{"node_id":"` + id1 + `","initial":{"latency_ms":10},"deep":{"avg_latency_ms":0,"jitter_ms":0}}]}`)
	if resultsHash(withoutDeep) == resultsHash(withDeep) {
		t.Fatal("deep presence did not change the hash")
	}

	streamingA := decode(`{"results":[{"node_id":"` + id1 + `","initial":{"latency_ms":10},"deep":{"avg_latency_ms":0,"jitter_ms":0,"streaming":{"b":true,"a":false}}}]}`)
	streamingB := decode(`{"results":[{"node_id":"` + id1 + `","initial":{"latency_ms":10},"deep":{"avg_latency_ms":0,"jitter_ms":0,"streaming":{"a":false,"b":true}}}]}`)
	if resultsHash(streamingA) != resultsHash(streamingB) {
		t.Fatal("streaming map insertion order changed the hash")
	}

	nilReason := decode(`{"results":[{"node_id":"` + id1 + `","initial":{"latency_ms":10}}]}`)
	emptyReason := decode(`{"results":[{"node_id":"` + id1 + `","initial":{"latency_ms":10,"fail_reason":""}}]}`)
	if resultsHash(nilReason) != resultsHash(emptyReason) {
		t.Fatal("nil and empty fail reason produced different hashes")
	}
}

// P2-2: same run id + same content is an idempotent retry; different
// content (changed measurement, growth) conflicts; legacy rows without a
// hash keep the shrinkage-only rule.
func TestPostResultsRunIDContentConflicts(t *testing.T) {
	const runID = "00000000-0000-0000-0000-000000000099"
	const id1 = "00000000-0000-0000-0000-000000000001"
	const id2 = "00000000-0000-0000-0000-000000000002"
	bodyA := `{"results":[{"node_id":"` + id1 + `","initial":{"latency_ms":10}}]}`
	bodyChanged := `{"results":[{"node_id":"` + id1 + `","initial":{"latency_ms":11}}]}`
	bodyGrowth := `{"results":[{"node_id":"` + id1 + `","initial":{"latency_ms":10}},{"node_id":"` + id2 + `","initial":{"latency_ms":20}}]}`

	decoded, err := decodeResults([]byte(bodyA))
	if err != nil {
		t.Fatal(err)
	}
	storedHash := resultsHash(decoded.Results)

	tests := []struct {
		name           string
		body           string
		submittedCount int64
		nodeCount      int64
		resultsHash    string
		wantStatus     int
		// consume: an exact-content duplicate finishes the best-effort
		// retest consumption the first POST may have missed; the legacy
		// no-hash duplicate cannot prove its ids were persisted and
		// must not consume.
		consume bool
	}{
		{name: "same content", body: bodyA, submittedCount: 1, nodeCount: 1, resultsHash: storedHash, wantStatus: http.StatusOK, consume: true},
		{name: "changed latency", body: bodyChanged, submittedCount: 1, nodeCount: 1, resultsHash: storedHash, wantStatus: http.StatusConflict},
		{name: "growth", body: bodyGrowth, submittedCount: 1, nodeCount: 1, resultsHash: storedHash, wantStatus: http.StatusConflict},
		{name: "legacy shrinkage", body: bodyA, submittedCount: 0, nodeCount: 2, resultsHash: "", wantStatus: http.StatusConflict},
		{name: "legacy same count different content", body: bodyGrowth, submittedCount: 0, nodeCount: 2, resultsHash: "", wantStatus: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps := []dbtest.Step{{
				SQL:     "checker_runs",
				Columns: "id checker_tag node_count submitted_count results_hash completed_at",
				Rows: []dbtest.Row{{
					runID, "default", tt.nodeCount, tt.submittedCount, tt.resultsHash, time.Now(),
				}},
			}}
			if tt.consume {
				steps = append(steps,
					dbtest.Step{SQL: "BEGIN", Write: true},
					dbtest.Step{SQL: "FOR UPDATE", Columns: "value", Args: dbtest.Row{cfquota.RetestClaimKey("default")}},
					dbtest.Step{SQL: "COMMIT", Write: true},
				)
			}
			db := dbtest.Open(t, steps...)
			h := NewHandler(db, nil, nil, nil, nil, nil)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/results", strings.NewReader(tt.body))
			c.Request.Header.Set("X-Check-Run-Id", runID)
			h.PostResults(c)

			if w.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", w.Code, tt.wantStatus, w.Body.String())
			}
			if tt.wantStatus == http.StatusOK && w.Body.String() != `{"accepted":0,"duplicate":true}` {
				t.Fatalf("unexpected duplicate response: %s", w.Body.String())
			}
		})
	}
}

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

// Regression guard for A1 (batched lock recheck dropping checks past the
// first 5000-id batch). The clause-accumulation failure reproduces on
// PostgreSQL; on SQLite this asserts the end-to-end count contract.
func TestPersistRoundKeepsKnownNodesAcrossBatches(t *testing.T) {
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
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.Exec("CREATE TABLE nodes (id text PRIMARY KEY)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&model.CheckerRun{},
		&model.CheckWork{},
		&model.NodeInitialCheck{},
		&model.NodeDeepCheck{},
	); err != nil {
		t.Fatal(err)
	}

	const nodeCount = 5001
	now := time.Now()
	runID := uuid.New()
	initial := make([]model.NodeInitialCheck, nodeCount)
	for i := range initial {
		nodeID := uuid.New()
		if err := db.Exec("INSERT INTO nodes (id) VALUES (?)", nodeID).Error; err != nil {
			t.Fatal(err)
		}
		initial[i] = model.NodeInitialCheck{
			NodeID:     nodeID,
			CheckRunID: runID,
			CheckerTag: "edge",
			LatencyMs:  10,
			CheckedAt:  now,
		}
	}

	run := model.CheckerRun{
		ID:          runID,
		CheckerTag:  "edge",
		CompletedAt: now,
	}
	work := model.CheckWork{RunID: runID, CreatedAt: now}
	if err := persistRound(db, run, initial, nil, work, false); err != nil {
		t.Fatal(err)
	}

	var storedRun model.CheckerRun
	if err := db.First(&storedRun, "id = ?", runID).Error; err != nil {
		t.Fatal(err)
	}
	if storedRun.NodeCount != nodeCount {
		t.Fatalf("stored run node count = %d, want %d", storedRun.NodeCount, nodeCount)
	}

	var storedChecks int64
	if err := db.Model(&model.NodeInitialCheck{}).Where("check_run_id = ?", runID).Count(&storedChecks).Error; err != nil {
		t.Fatal(err)
	}
	if storedChecks != nodeCount {
		t.Fatalf("stored initial checks = %d, want %d", storedChecks, nodeCount)
	}
}
