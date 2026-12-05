package cache

import (
	"testing"

	"github.com/google/uuid"
)

// hasDeepEvidence decides whether a node carries anything beyond a latency
// reading. An empty streaming map and a zero speed mean "never deep-checked",
// which must stay distinct from "checked and found nothing".
func TestHasDeepEvidence(t *testing.T) {
	cases := []struct {
		name  string
		entry *NodeCacheEntry
		want  bool
	}{
		{"nil entry", nil, false},
		{"no evidence at all", &NodeCacheEntry{}, false},
		{"streaming only", &NodeCacheEntry{StreamingResult: map[string]bool{"netflix": true}}, true},
		{"speed only", &NodeCacheEntry{SpeedKbps: 12000}, true},
		{"empty streaming map is not evidence", &NodeCacheEntry{StreamingResult: map[string]bool{}}, false},
	}
	for _, c := range cases {
		if got := hasDeepEvidence(c.entry); got != c.want {
			t.Errorf("%s: hasDeepEvidence = %v, want %v", c.name, got, c.want)
		}
	}
}

// decodeStreaming must not turn malformed input into an empty-but-present map:
// distribution treats a nil map as "no data", while an empty map would claim a
// measurement that never happened.
func TestDecodeStreaming(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want map[string]bool
	}{
		{"empty string", "", nil},
		{"empty object", "{}", nil},
		{"malformed", "{not json", nil},
		{"valid", `{"netflix":true,"disney":false}`, map[string]bool{"netflix": true, "disney": false}},
	}
	for _, c := range cases {
		got := decodeStreaming(c.raw)
		if len(got) != len(c.want) {
			t.Errorf("%s: decodeStreaming(%q) = %v, want %v", c.name, c.raw, got, c.want)
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s: key %q = %v, want %v", c.name, k, got[k], v)
			}
		}
	}
}

// chunkUUIDs keeps IN-lists inside a driver's parameter limit. A batch size of 0
// or less means "no limit", which must still return the whole slice rather than
// dropping it.
func TestChunkUUIDs(t *testing.T) {
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()}

	if got := chunkUUIDs(nil, 2); got != nil {
		t.Errorf("nil input should yield nil, got %v", got)
	}
	if got := chunkUUIDs(ids, 0); len(got) != 1 || len(got[0]) != 5 {
		t.Errorf("batch size 0 should yield one batch of 5, got %d batches", len(got))
	}
	if got := chunkUUIDs(ids, 100); len(got) != 1 || len(got[0]) != 5 {
		t.Errorf("batch size above length should yield one batch, got %d", len(got))
	}
	got := chunkUUIDs(ids, 2)
	if len(got) != 3 {
		t.Fatalf("5 ids in batches of 2 = %d batches, want 3", len(got))
	}
	if len(got[0]) != 2 || len(got[1]) != 2 || len(got[2]) != 1 {
		t.Fatalf("unexpected batch sizes: %d,%d,%d", len(got[0]), len(got[1]), len(got[2]))
	}
	// Every id must appear exactly once: a batching bug here silently drops
	// nodes from the cache rebuild.
	seen := map[uuid.UUID]int{}
	for _, batch := range got {
		for _, id := range batch {
			seen[id]++
		}
	}
	if len(seen) != len(ids) {
		t.Fatalf("batching produced %d distinct ids, want %d", len(seen), len(ids))
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("id %s appears %d times, want 1", id, n)
		}
	}
}
