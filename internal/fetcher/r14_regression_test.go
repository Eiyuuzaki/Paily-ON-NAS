package fetcher

import (
	"strings"
	"testing"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/google/uuid"
)

// R14/C-04: failed results carrying nodes get the same per-result
// node-count and per-node byte limits as successful snapshots.
func TestValidSnapshotFailedResultNodeLimits(t *testing.T) {
	sourceID := uuid.New()

	small := []map[string]interface{}{{"type": "http"}}
	if !validSnapshot(api.FetchResult{SourceId: sourceID, Success: false, Nodes: &small}) {
		t.Fatal("failed result with a small node list must stay valid")
	}

	many := make([]map[string]interface{}, maxNodesPerResult+1)
	for i := range many {
		many[i] = map[string]interface{}{"type": "http"}
	}
	if validSnapshot(api.FetchResult{SourceId: sourceID, Success: false, Nodes: &many}) {
		t.Fatal("failed result over the node-count limit accepted")
	}

	oversize := []map[string]interface{}{{"type": "http", "name": strings.Repeat("x", maxNodeBytes)}}
	if validSnapshot(api.FetchResult{SourceId: sourceID, Success: false, Nodes: &oversize}) {
		t.Fatal("failed result with an oversize node accepted")
	}

	emptyEntry := []map[string]interface{}{nil}
	if validSnapshot(api.FetchResult{SourceId: sourceID, Success: false, Nodes: &emptyEntry}) {
		t.Fatal("failed result with an empty node entry accepted")
	}
}
