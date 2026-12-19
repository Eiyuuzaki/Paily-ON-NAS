package scoring

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

const speedEvidenceHistoryColumns = "id node_id checker_tag avg_latency_ms jitter_ms speed_kbps streaming_result metadata source checked_at"

// Audit B2-M4: with post-cutoff direct records present, a missing post-cutoff
// speed reading means "unmeasured under the new method" — the loader must not
// fall back to pre-cutoff readings. dbtest fails on any unexpected third
// query, which is what proves the fallback did not run.
func TestLoadSpeedEvidenceNoFallbackWhenPostCutoffDirectExists(t *testing.T) {
	now := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	nodeID := uuid.New()

	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "speed_kbps > 0",
			Columns: speedEvidenceHistoryColumns,
			Check: func(query string) {
				if !strings.Contains(query, "checked_at >=") {
					t.Errorf("initial speed query must apply the history cutoff: %s", query)
				}
			},
		},
		dbtest.Step{
			SQL:     "count(*)",
			Columns: "count",
			Rows:    []dbtest.Row{{1}},
			Check: func(query string) {
				if !strings.Contains(query, `FROM "node_deep_checks"`) ||
					!strings.Contains(query, "node_id =") ||
					!strings.Contains(query, "checker_tag =") ||
					!strings.Contains(query, "source =") ||
					!strings.Contains(query, "checked_at >=") {
					t.Errorf("existence query must scope post-cutoff direct records: %s", query)
				}
				if strings.Contains(query, "speed_kbps") {
					t.Errorf("existence query must include latency-only records: %s", query)
				}
			},
		},
	)
	svc := NewService(db)

	speed, err := svc.loadSpeedEvidence(
		context.Background(), nodeID, "tag-a", since, now, 48*time.Hour,
	)
	if err != nil {
		t.Fatalf("loadSpeedEvidence: %v", err)
	}
	if speed != 0 {
		t.Fatalf("speed = %d, want 0", speed)
	}
}

// The all-history fallback still applies when the node has no post-cutoff
// direct records at all, mirroring loadDirectRecords.
func TestLoadSpeedEvidenceFallsBackWhenNoPostCutoffDirect(t *testing.T) {
	now := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	newestRecordAt := since.Add(-30 * time.Minute)
	nodeID := uuid.New()

	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "speed_kbps > 0",
			Columns: speedEvidenceHistoryColumns,
			Check: func(query string) {
				if !strings.Contains(query, "checked_at >=") {
					t.Errorf("initial speed query must apply the history cutoff: %s", query)
				}
			},
		},
		dbtest.Step{
			SQL:     "count(*)",
			Columns: "count",
			Rows:    []dbtest.Row{{0}},
			Check: func(query string) {
				if !strings.Contains(query, "checked_at >=") {
					t.Errorf("existence query must apply the history cutoff: %s", query)
				}
				if strings.Contains(query, "speed_kbps") {
					t.Errorf("existence query must include latency-only records: %s", query)
				}
			},
		},
		dbtest.Step{
			SQL:     "speed_kbps > 0",
			Columns: speedEvidenceHistoryColumns,
			Rows: []dbtest.Row{{
				1, nodeID.String(), "tag-a", 0, 0, 200,
				"{}", "{}", "direct", since.Add(-time.Hour),
			}},
			Check: func(query string) {
				if strings.Contains(query, "checked_at >=") {
					t.Errorf("fallback speed query must allow older evidence: %s", query)
				}
			},
		},
	)
	svc := NewService(db)

	speed, err := svc.loadSpeedEvidence(
		context.Background(), nodeID, "tag-a", since, newestRecordAt, time.Hour,
	)
	if err != nil {
		t.Fatalf("loadSpeedEvidence: %v", err)
	}
	if speed != 200 {
		t.Fatalf("speed = %d, want 200", speed)
	}
}
