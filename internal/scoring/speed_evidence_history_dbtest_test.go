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

// F1-6: latency-only post-cutoff records must not block the fallback to
// the node's own older speed reading; freshness against the newest
// record is the guard. The previous directCount gate counted those
// latency-only rows and zeroed the speed of any node whose last speed
// probe predated the cutoff.
func TestLoadSpeedEvidenceFallsBackPastLatencyOnlyRecords(t *testing.T) {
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

	// newestRecordAt = now models fresh latency-only records after the
	// cutoff; the pre-cutoff reading is 25h old, inside the 48h window.
	speed, err := svc.loadSpeedEvidence(
		context.Background(), nodeID, "tag-a", since, now, 48*time.Hour,
	)
	if err != nil {
		t.Fatalf("loadSpeedEvidence: %v", err)
	}
	if speed != 200 {
		t.Fatalf("speed = %d, want 200", speed)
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

// A post-cutoff speed reading is always preferred: the fallback must not
// run at all. dbtest fails on any unexpected second query.
func TestLoadSpeedEvidencePrefersPostCutoffReading(t *testing.T) {
	now := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	nodeID := uuid.New()

	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "speed_kbps > 0",
			Columns: speedEvidenceHistoryColumns,
			Rows: []dbtest.Row{{
				1, nodeID.String(), "tag-a", 0, 0, 300,
				"{}", "{}", "direct", since.Add(time.Hour),
			}},
			Check: func(query string) {
				if !strings.Contains(query, "checked_at >=") {
					t.Errorf("initial speed query must apply the history cutoff: %s", query)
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
	if speed != 300 {
		t.Fatalf("speed = %d, want 300", speed)
	}
}
