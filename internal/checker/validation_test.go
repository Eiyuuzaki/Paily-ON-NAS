package checker

import (
	"testing"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

func uuidOf(s string) openapi_types.UUID {
	return openapi_types.UUID(uuid.MustParse(s))
}

// A checker that held results through an outage can say when it measured them;
// the server must not trust the value blindly in either direction.
func TestCheckTimestampClamps(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-2 * time.Hour)
	ancient := now.Add(-72 * time.Hour)
	future := now.Add(5 * time.Minute)

	if got := checkTimestamp(nil, now); !got.Equal(now) {
		t.Fatalf("absent timestamp: got %v, want submission time %v", got, now)
	}
	if got := checkTimestamp(&recent, now); !got.Equal(recent) {
		t.Fatalf("in-range timestamp was altered: got %v, want %v", got, recent)
	}
	if got := checkTimestamp(&future, now); !got.Equal(now) {
		t.Fatalf("future timestamp: got %v, want clamped to %v", got, now)
	}
	if got := checkTimestamp(&ancient, now); !got.Equal(now.Add(-maxCheckAge)) {
		t.Fatalf("stale timestamp: got %v, want clamped to %v", got, now.Add(-maxCheckAge))
	}
}

func TestClampIntRange(t *testing.T) {
	cases := []struct{ in, lo, hi, want int }{
		{-1, -1, 60000, -1},
		{-5, -1, 60000, -1},
		{250, -1, 60000, 250},
		{999999, -1, 60000, 60000},
		{-3, 0, 60000, 0},
	}
	for _, c := range cases {
		if got := clampIntRange(c.in, c.lo, c.hi); got != c.want {
			t.Fatalf("clampIntRange(%d,%d,%d) = %d, want %d", c.in, c.lo, c.hi, got, c.want)
		}
	}
}

// A retried POST must be recognised; a genuinely new round must not be.
func TestBatchDeduperWindow(t *testing.T) {
	d := newBatchDeduper()
	now := time.Now()
	var key [32]byte
	key[0] = 1

	if d.SeenRecently(key, now) {
		t.Fatal("first submission was treated as a duplicate")
	}
	if !d.SeenRecently(key, now.Add(5*time.Minute)) {
		t.Fatal("retry inside the window was not deduplicated")
	}
	if d.SeenRecently(key, now.Add(duplicateBatchTTL+time.Minute)) {
		t.Fatal("submission after the window was still deduplicated")
	}
}

// The map must stay bounded even under a flood of distinct payloads.
func TestBatchDeduperStaysBounded(t *testing.T) {
	d := newBatchDeduper()
	now := time.Now()
	for i := 0; i < duplicateBatchMax*3; i++ {
		var key [32]byte
		key[0] = byte(i)
		key[1] = byte(i >> 8)
		d.SeenRecently(key, now)
	}
	if got := len(d.seen); got > duplicateBatchMax {
		t.Fatalf("dedupe map grew to %d entries, want <= %d", got, duplicateBatchMax)
	}
}

// Records must carry the validated values: zero ids dropped, out-of-range
// measurements clamped, and the client timestamp honoured when in range.
func TestBuildCheckRecordsValidates(t *testing.T) {
	h := &Handler{}
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	measuredAt := now.Add(-90 * time.Minute)

	results := []api.CheckResult{
		{ // valid, with client timestamp
			NodeId:    uuidOf("11111111-1111-1111-1111-111111111111"),
			CheckedAt: &measuredAt,
			Initial:   api.CheckInitialResult{LatencyMs: 120},
			Deep: &api.CheckDeepResult{
				AvgLatencyMs: 140,
				JitterMs:     10,
			},
		},
		{ // zero id: dropped
			Initial: api.CheckInitialResult{LatencyMs: 99},
		},
		{ // out-of-range measurements: clamped, not stored raw
			NodeId:  uuidOf("22222222-2222-2222-2222-222222222222"),
			Initial: api.CheckInitialResult{LatencyMs: 10_000_000},
			Deep: &api.CheckDeepResult{
				AvgLatencyMs: -20,
				JitterMs:     99_999_999,
			},
		},
	}

	initial, deep, nodeIDs, _, _ := h.buildCheckRecords(results, "default", uuid.New(), now)

	if len(initial) != 2 {
		t.Fatalf("initial rows = %d, want 2 (zero id dropped)", len(initial))
	}
	if len(deep) != 2 {
		t.Fatalf("deep rows = %d, want 2", len(deep))
	}
	if !initial[0].CheckedAt.Equal(measuredAt) {
		t.Fatalf("client timestamp not honoured: got %v, want %v", initial[0].CheckedAt, measuredAt)
	}
	if initial[1].LatencyMs != maxCheckLatencyMs {
		t.Fatalf("latency not clamped: got %d, want %d", initial[1].LatencyMs, maxCheckLatencyMs)
	}
	if deep[1].AvgLatencyMs != 0 {
		t.Fatalf("avg latency not clamped: got %d, want 0", deep[1].AvgLatencyMs)
	}
	if deep[1].JitterMs != maxCheckJitterMs {
		t.Fatalf("jitter not clamped: got %d, want %d", deep[1].JitterMs, maxCheckJitterMs)
	}
	if len(nodeIDs) != 2 {
		t.Fatalf("node ids = %d, want 2", len(nodeIDs))
	}
}
