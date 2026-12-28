package checker

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestUrgentProtocolA3HTTP(t *testing.T) {
	db := pgtest.Open(t)

	nodeID := uuid.New()
	node := model.Node{
		ID:        nodeID,
		Hash:      nodeID.String(),
		Raw:       `{"server":"8.8.8.8"}`,
		Server:    "8.8.8.8",
		Protocol:  "http",
		CreatedAt: time.Now().Add(-72 * time.Hour),
	}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("create dispatchable node: %v", err)
	}

	h := NewHandler(db, nil, nil, NoopScoring{}, NoopCacheRebuild{}, nil)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("checker_tag", "default")
		c.Next()
	})
	router.GET("/nodes", h.GetNodes)
	router.POST("/urgent", h.UrgentEnqueue)
	router.GET("/pending", h.UrgentPending)
	router.POST("/results", h.PostResults)

	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 10 * time.Second

	request := func(method, path, body string, headers map[string]string, wantStatus int) (http.Header, []byte) {
		t.Helper()

		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("build %s %s: %v", method, path, err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for name, value := range headers {
			req.Header.Set(name, value)
		}

		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()

		responseBody, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s %s response: %v", method, path, err)
		}
		if resp.StatusCode != wantStatus {
			t.Fatalf("%s %s: status=%d, want=%d, body=%s",
				method, path, resp.StatusCode, wantStatus, responseBody)
		}
		return resp.Header, responseBody
	}

	assertPending := func(want int) {
		t.Helper()

		_, body := request(http.MethodGet, "/pending", "", nil, http.StatusOK)
		var response struct {
			Pending *int `json:"pending"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			t.Fatalf("decode pending response: %v; body=%s", err, body)
		}
		if response.Pending == nil {
			t.Fatalf("pending response missing pending field: %s", body)
		}
		if *response.Pending != want {
			t.Fatalf("pending=%d, want=%d; body=%s", *response.Pending, want, body)
		}
	}

	runID := uuid.New().String()
	assertClaim := func(headers http.Header, body []byte) {
		t.Helper()

		if got := headers.Get("X-Check-Run-Id"); got != runID {
			t.Fatalf("X-Check-Run-Id=%q, want=%q", got, runID)
		}
		var response struct {
			Nodes []struct {
				ID uuid.UUID `json:"id"`
			} `json:"nodes"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			t.Fatalf("decode urgent nodes: %v; body=%s", err, body)
		}
		for _, entry := range response.Nodes {
			if entry.ID == nodeID {
				return
			}
		}
		t.Fatalf("urgent response missing node %s: %s", nodeID, body)
	}

	assertOneDeepObservation := func() {
		t.Helper()

		var count int64
		if err := db.Model(&model.NodeDeepCheck{}).
			Where("node_id = ?", nodeID).
			Count(&count).Error; err != nil {
			t.Fatalf("count deep observations: %v", err)
		}
		if count != 1 {
			t.Fatalf("deep observations for node %s=%d, want=1", nodeID, count)
		}
	}

	enqueueBody := fmt.Sprintf(`{"node_ids":["%s"]}`, nodeID)
	request(http.MethodPost, "/urgent", enqueueBody, nil, http.StatusOK)
	assertPending(1)

	// Supply the lease header to isolate validation of the missing run ID.
	request(http.MethodGet, "/nodes?mode=urgent", "", map[string]string{
		"X-Check-Lease-Minutes": "10",
	}, http.StatusBadRequest)

	// Supply a valid run ID to isolate validation of the missing lease.
	request(http.MethodGet, "/nodes?mode=urgent", "", map[string]string{
		"X-Check-Run-Id": runID,
	}, http.StatusBadRequest)

	claimHeaders := map[string]string{
		"X-Check-Run-Id":        runID,
		"X-Check-Lease-Minutes": "10",
	}
	headers, body := request(http.MethodGet, "/nodes?mode=urgent", "", claimHeaders, http.StatusOK)
	assertClaim(headers, body)

	// Simulate losing the first response: retry without completing the lease.
	headers, body = request(http.MethodGet, "/nodes?mode=urgent", "", claimHeaders, http.StatusOK)
	assertClaim(headers, body)

	resultsBody := fmt.Sprintf(
		`{"results":[{"node_id":"%s","initial":{"latency_ms":38},"deep":{"avg_latency_ms":41,"jitter_ms":3,"region":"ZZ","region_source":"native_egress"}}]}`,
		nodeID,
	)
	resultsHeaders := map[string]string{
		"X-Check-Run-Id": runID,
		"X-Check-Urgent": "1",
	}

	// Another valid node is in the database but not part of this lease.
	// Reject the whole transaction, including durable work, then retry the
	// original run with its own observation.
	other := model.Node{ID: uuid.New(), Hash: uuid.NewString(), Raw: "{}", Server: "example.invalid", Protocol: "http"}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	mixed := strings.TrimSuffix(resultsBody, `]}`) + fmt.Sprintf(`,{"node_id":"%s","initial":{"latency_ms":17}}]}`, other.ID)
	request(http.MethodPost, "/results", mixed, resultsHeaders, http.StatusConflict)
	for _, table := range []string{"checker_runs", "check_works", "node_initial_checks", "node_deep_checks"} {
		var count int64
		if err := db.Table(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("mixed round persisted %s: count=%d err=%v", table, count, err)
		}
	}
	headers, body = request(http.MethodGet, "/nodes?mode=urgent", "", claimHeaders, http.StatusOK)
	assertClaim(headers, body)
	request(http.MethodPost, "/results", resultsBody, resultsHeaders, http.StatusNoContent)
	assertOneDeepObservation()

	request(http.MethodPost, "/results", resultsBody, resultsHeaders, http.StatusOK)
	assertOneDeepObservation()

	assertPending(0)
}
