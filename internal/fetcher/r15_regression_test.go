package fetcher

import (
	"testing"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/google/uuid"
)

// Failed results must not carry an unbounded NodeCount value (audit R15/C-07).
func TestValidSnapshotFailedResultNodeCountCapR15C07(t *testing.T) {
	sourceID := uuid.New()
	cases := []struct {
		name string
		n    int
		want bool
	}{
		{"negative", -1, false},
		{"at limit", maxNodesPerResult, true},
		{"over limit", maxNodesPerResult + 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := tc.n
			got := validSnapshot(api.FetchResult{SourceId: sourceID, Success: false, NodeCount: &n})
			if got != tc.want {
				t.Fatalf("validSnapshot(NodeCount=%d) = %v, want %v", tc.n, got, tc.want)
			}
		})
	}
}
