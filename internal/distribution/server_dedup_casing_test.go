package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

func TestDedupeSameServerIgnoresServerCase(t *testing.T) {
	upper := bucketEntry(t, "secure-HK", "EDGE.example", false, 0.90)
	lower := *upper
	lower.Server = "edge.example"

	upperKey, lowerKey := dedupeKey(upper), dedupeKey(&lower)
	if upperKey == "" || upperKey != lowerKey {
		t.Fatalf("server casing changed dedupe key: %q != %q", upperKey, lowerKey)
	}

	sel := *currentSelection()
	sel.SameServerDedup = true
	got := dedupeSameServer(&sel, []*cache.NodeCacheEntry{upper, &lower})
	if len(got) != 1 {
		t.Fatalf("shipped %d entries for one backend, want 1", len(got))
	}

	// Key normalization must not rewrite either cache-owned server spelling.
	if upper.Server != "EDGE.example" {
		t.Fatalf("dedupe rewrote server to %q", upper.Server)
	}
	if lower.Server != "edge.example" {
		t.Fatalf("dedupe rewrote server to %q", lower.Server)
	}
}
