package cleanup

import (
	"context"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// Cross-review P2-9: orphan tag-score pruning is one set-based DELETE
// (anti-join against direct deep checks), and its row count feeds the
// rebuild trigger.
func TestPruneOrphanTagScores(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{
		SQL:   "DELETE FROM node_tag_scores",
		Write: true,
		Check: func(query string) {
			for _, want := range []string{"LEFT JOIN node_deep_checks", "d.source = 'direct'", "d.node_id IS NULL"} {
				if !strings.Contains(query, want) {
					t.Errorf("prune query missing %q: %.200s", want, query)
				}
			}
		},
	})
	rows, err := pruneOrphanTagScores(context.Background(), db)
	if err != nil {
		t.Fatalf("pruneOrphanTagScores() error = %v", err)
	}
	// dbtest write steps report one affected row.
	if rows != 1 {
		t.Fatalf("pruneOrphanTagScores() rows = %d, want 1", rows)
	}
}
