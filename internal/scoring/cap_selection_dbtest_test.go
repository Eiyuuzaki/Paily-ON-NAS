package scoring

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// Audit B2-M3: the unmeasured-cap repair must select by per-tag score. A node
// whose tags average under the cap can still carry a violating tag, so the
// candidate query must not filter on the node aggregate.
func TestRecomputeUnmeasuredCappedScoresSelectsPerTag(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{
		SQL:     "FROM node_tag_scores",
		Columns: "node_id checker_tag",
		Check: func(query string) {
			if !strings.Contains(query, "node_tag_scores") ||
				!strings.Contains(query, "s.score >") {
				t.Errorf("candidate query must filter by per-tag score: %s", query)
			}
			if strings.Contains(query, "n.score") {
				t.Errorf("candidate query must not use the node aggregate score: %s", query)
			}
			if !strings.Contains(query, "n.archived_at IS NULL") ||
				!strings.Contains(query, "n.alive") {
				t.Errorf("candidate query must restrict node eligibility: %s", query)
			}
			if strings.Contains(query, "speed_kbps") {
				t.Errorf("candidate query must not filter speed evidence: %s", query)
			}
		},
	})
	svc := NewService(db)
	svc.params = scoreParams{unmeasuredCap: 0.84}
	svc.paramsExpireAt = time.Now().Add(time.Hour)

	updated, err := svc.RecomputeUnmeasuredCappedScores(context.Background())
	if err != nil {
		t.Fatalf("RecomputeUnmeasuredCappedScores: %v", err)
	}
	if updated != 0 {
		t.Fatalf("updated = %d, want 0", updated)
	}
}
