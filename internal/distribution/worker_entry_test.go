package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

func TestIsCFEntryUsesRebuildFlag(t *testing.T) {
	// A scan-named entry (raw name HKG-055) carries no CF- prefix but the cache
	// marks it as one of our Workers; it must land under the per-Worker cap.
	scanNamed := &cache.NodeCacheEntry{
		Raw:         `{"name":"HKG-055","server":"104.16.157.237","servername":"dcf1-llieowell.pages.dev"}`,
		WorkerEntry: true,
	}
	if !isCFEntry(scanNamed) {
		t.Fatalf("isCFEntry=false for a WorkerEntry node")
	}

	// Legacy fallback: the CF- name prefix still classifies rows whose source
	// rows are missing.
	prefixed := &cache.NodeCacheEntry{Raw: `{"name":"CF-HK-01","server":"104.16.0.1"}`}
	if !isCFEntry(prefixed) {
		t.Fatalf("isCFEntry=false for a CF- name without the flag")
	}

	// A third-party node stays out of the CF bucket.
	thirdParty := &cache.NodeCacheEntry{Raw: `{"name":"HKG-057","server":"104.17.145.101"}`}
	if isCFEntry(thirdParty) {
		t.Fatalf("isCFEntry=true for a third-party node")
	}

	if isCFEntry(nil) {
		t.Fatalf("isCFEntry(nil)=true")
	}
}
