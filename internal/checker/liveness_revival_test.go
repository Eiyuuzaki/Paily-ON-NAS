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
			SQL:   "UPDATE",
			Write: true,
			Check: func(query string) {
				set := strings.SplitN(query, " WHERE ", 2)[0]
				if !strings.Contains(set, `"alive"`) || !strings.Contains(set, `"archived_at"`) {
					t.Fatalf("alive vote must update alive and archived_at: %s", query)
				}
				if strings.Contains(query, "archived_at IS NULL") {
					t.Fatalf("alive vote must not retain the archive guard: %s", query)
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
