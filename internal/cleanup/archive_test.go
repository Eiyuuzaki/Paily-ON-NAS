package cleanup

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"gorm.io/gorm"
)

// C-M1: matching evidence inside the candidate aggregate is insufficient;
// the UPDATE must also expose correlated evidence predicates outside IN.
func TestArchiveOuterEvidencePredicates(t *testing.T) {
	ctx := context.Background()
	cutoff := time.Date(2026, time.November, 20, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		archive func(*gorm.DB) (int64, error)
		success string
		keep    []string
	}{
		{
			name: "archiveNeverAliveNodes",
			archive: func(db *gorm.DB) (int64, error) {
				return archiveNeverAliveNodes(ctx, db, cutoff)
			},
			success: "NOT EXISTS (SELECT 1 FROM node_initial_checks c WHERE c.node_id = nodes.id AND c.latency_ms <> -1)",
			keep: []string{
				"MAX(CASE WHEN latency_ms <> -1 THEN 1 ELSE 0 END) AS has_success",
				"MAX(checked_at) AS last_probe",
				"GROUP BY node_id",
				"n.created_at < ",
				"c.has_success = 0",
				"c.last_probe > ",
			},
		},
		{
			name: "archiveNeverAliveByChecks",
			archive: func(db *gorm.DB) (int64, error) {
				return archiveNeverAliveByChecks(ctx, db, 5)
			},
			success: "NOT EXISTS (SELECT 1 FROM node_initial_checks c WHERE c.node_id = nodes.id AND c.latency_ms <> -1)",
			keep: []string{
				"COUNT(*) AS checks",
				"MAX(CASE WHEN latency_ms <> -1 THEN 1 ELSE 0 END) AS has_success",
				"MAX(checked_at) AS last_probe",
				"GROUP BY node_id",
				"c.has_success = 0 AND c.checks >= ",
				"c.last_probe > ",
			},
		},
		{
			name: "archiveStaleDeadNodes",
			archive: func(db *gorm.DB) (int64, error) {
				return archiveStaleDeadNodes(ctx, db, cutoff)
			},
			success: "NOT EXISTS (SELECT 1 FROM node_initial_checks c WHERE c.node_id = nodes.id AND c.latency_ms <> -1 AND c.checked_at > ",
			keep: []string{
				"MAX(CASE WHEN latency_ms <> -1 THEN checked_at END) AS last_success",
				"MAX(checked_at) AS last_probe",
				"GROUP BY node_id",
				"CASE WHEN c.last_success IS NULL OR n.last_success_at > c.last_success THEN n.last_success_at ELSE c.last_success END) <= ",
				"c.last_probe > ",
			},
		},
		{
			name: "archiveExhaustedNodes",
			archive: func(db *gorm.DB) (int64, error) {
				return archiveExhaustedNodes(ctx, db, cutoff, 20)
			},
			success: "NOT EXISTS (SELECT 1 FROM node_initial_checks c WHERE c.node_id = nodes.id AND c.latency_ms >= 0 AND c.checked_at > ",
			keep: []string{
				"WITH evidence AS (",
				"MAX(CASE WHEN latency_ms >= 0 THEN checked_at END) AS last_success",
				"MAX(checked_at) AS last_probe",
				"GROUP BY node_id",
				"failures AS (",
				"SELECT c.node_id, COUNT(*) AS checks",
				"JOIN nodes n ON n.id = c.node_id",
				"c.latency_ms < 0 AND c.checked_at > (CASE WHEN e.last_success IS NULL OR n.last_success_at > e.last_success THEN n.last_success_at ELSE e.last_success END) GROUP BY c.node_id",
				"f.checks >= ",
				"CASE WHEN e.last_success IS NULL OR n.last_success_at > e.last_success THEN n.last_success_at ELSE e.last_success END) <= ",
				"e.last_probe > ",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			candidateID := "candidate-page-id-1"
			db := dbtest.Open(t,
				dbtest.Step{
					SQL:     "SELECT n.id FROM nodes n WHERE n.alive = false AND n.archived_at IS NULL",
					Columns: "id",
					Rows:    []dbtest.Row{{candidateID}},
					Check: func(query string) {
						query = strings.Join(strings.Fields(query), " ")
						if strings.Contains(query, "n.id >") || !strings.Contains(query, "ORDER BY n.id LIMIT") {
							t.Errorf("unexpected first candidate page query: %s", query)
						}
						if strings.Contains(query, "GROUP BY") {
							t.Errorf("candidate page query must not aggregate full history: %s", query)
						}
					},
				},
				dbtest.Step{SQL: "BEGIN", Write: true},
				dbtest.Step{SQL: "ORDER BY id FOR NO KEY UPDATE", Columns: "id"},
				dbtest.Step{
					SQL:   "UPDATE nodes SET archived_at =",
					Write: true,
					Check: func(query string) {
						query = strings.Join(strings.Fields(query), " ")
						at := strings.Index(query, " AND id IN (")
						if at < 0 {
							t.Fatalf("missing candidate IN subquery: %s", query)
						}
						outer, candidates := query[:at], query[at:]
						for _, want := range []string{
							"UPDATE nodes SET archived_at = $", // PG positional bind follows the WITH prefix
							tt.success,
							"AND EXISTS (SELECT 1 FROM node_initial_checks c WHERE c.node_id = nodes.id AND c.checked_at > ",
						} {
							if !strings.Contains(outer, want) {
								t.Errorf("outer UPDATE missing %q: %s", want, outer)
							}
						}
						for _, want := range tt.keep {
							if !strings.Contains(query, want) {
								t.Errorf("archive query missing %q: %s", want, query)
							}
						}
						for _, want := range []string{
							"n.alive = false AND n.archived_at IS NULL",
							"n.id IN (",
						} {
							if !strings.Contains(candidates, want) {
								t.Errorf("candidate query missing %q: %s", want, candidates)
							}
						}
						if !strings.Contains(query, "WHERE node_id IN (") {
							t.Errorf("history aggregate missing page ID filter: %s", query)
						}
					},
				},
				dbtest.Step{SQL: "COMMIT", Write: true})
			rows, err := tt.archive(db)
			if err != nil {
				t.Fatalf("%s() error = %v", tt.name, err)
			}
			if rows != 1 {
				t.Fatalf("%s() rows = %d, want 1", tt.name, rows)
			}
		})
	}
}
