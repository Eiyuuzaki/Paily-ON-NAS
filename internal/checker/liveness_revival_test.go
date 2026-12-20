package checker

import (
	"context"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestAliveVotesReviveArchivedNodesAndDeadVotesKeepGuard(t *testing.T) {
	aliveID, deadID := uuid.New(), uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "FROM node_initial_checks",
			Columns: "node_id ok_count bad_count",
			Rows: []dbtest.Row{
				{aliveID.String(), int64(1), int64(0)},
				{deadID.String(), int64(0), int64(1)},
			},
		},
		dbtest.Step{
			SQL:     "FOR UPDATE",
			Columns: "id",
			Rows: []dbtest.Row{
				{aliveID.String()},
				{deadID.String()},
			},
			Check: func(query string) {
				// C-M1 (defect A): Lock both verdict groups in cleanup
				// prune's id ASC order before either UPDATE can take locks.
				if !strings.Contains(query, "ORDER BY id") || !strings.Contains(query, "FOR UPDATE") {
					t.Fatalf("alive votes must lock nodes in id order: %s", query)
				}
			},
		},
		dbtest.Step{
			SQL:   "UPDATE",
			Write: true,
			Check: func(query string) {
				parts := strings.SplitN(query, " WHERE ", 2)
				set := parts[0]
				if !strings.Contains(set, `"alive"`) || !strings.Contains(set, `"archived_at"`) {
					t.Fatalf("alive vote must update alive and archived_at: %s", query)
				}
				if len(parts) != 2 {
					t.Fatalf("alive vote must have a guarded WHERE clause: %s", query)
				}
				where := parts[1]
				if !strings.Contains(where, "EXISTS") || !strings.Contains(where, "node_sources") {
					t.Fatalf("alive vote lost the mapping guard: %s", query)
				}

				// C-M1 (defect B): Merge the unmapped-archive regression
				// into this SQL-contract test because dbtest does not
				// execute predicates. The correlated guard must exclude
				// archived nodes without mappings from the entire UPDATE,
				// preserving both archived_at and alive.
				if !strings.Contains(where, "archived_at IS NULL OR EXISTS (SELECT 1 FROM node_sources WHERE node_id = nodes.id)") {
					t.Fatalf("alive vote must leave unmapped archived nodes untouched: %s", query)
				}
			},
		},
		dbtest.Step{
			SQL:   "UPDATE",
			Write: true,
			Check: func(query string) {
				if !strings.Contains(query, "archived_at IS NULL AND id IN") {
					t.Fatalf("dead vote lost the archive guard: %s", query)
				}
				if strings.Contains(strings.SplitN(query, " WHERE ", 2)[0], `"archived_at"`) {
					t.Fatalf("dead vote must not change archived_at: %s", query)
				}
			},
		},
	)

	// C-M1: dbtest's SQL callback cannot inspect bound NULL values.
	// Inspect the GORM update payload as well, so merely assigning a
	// non-NULL archived_at would not satisfy the revival contract.
	checkedNull := false
	if err := db.Callback().Update().Before("gorm:update").Register("test:c_m1_alive_null", func(tx *gorm.DB) {
		values, ok := tx.Statement.Dest.(map[string]any)
		if !ok {
			t.Errorf("unexpected alive update payload: %T", tx.Statement.Dest)
			return
		}
		if alive, _ := values["alive"].(bool); !alive {
			return
		}
		checkedNull = true
		if value, exists := values["archived_at"]; !exists || value != nil {
			t.Errorf("alive vote archived_at = %#v, present = %v; want explicit NULL", value, exists)
		}
	}); err != nil {
		t.Fatalf("register update assertion: %v", err)
	}

	dead, err := (&Handler{db: db}).batchAliveDecision(
		context.Background(), []uuid.UUID{aliveID, deadID}, uuid.New(), 240, 24,
	)
	if err != nil {
		t.Fatalf("batchAliveDecision() error = %v", err)
	}
	if len(dead) != 1 || dead[0] != deadID {
		t.Fatalf("batchAliveDecision() dead = %v, want [%s]", dead, deadID)
	}
	if !checkedNull {
		t.Fatal("alive vote did not execute the explicit NULL update")
	}
}
