package node

import (
	"context"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestNodeDeleteLocksParentBeforeChildren(t *testing.T) {
	id := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "nodes",
			Columns: "id",
			Rows:    []dbtest.Row{{id.String()}},
			Check: func(sql string) {
				if !strings.Contains(strings.ToUpper(sql), "FOR UPDATE") {
					t.Fatalf("node delete did not lock parent row: %s", sql)
				}
			},
		},
		dbtest.Step{SQL: "node_sources", Write: true},
		dbtest.Step{SQL: "node_initial_checks", Write: true},
		dbtest.Step{SQL: "node_deep_checks", Write: true},
		dbtest.Step{SQL: "node_tag_scores", Write: true},
		dbtest.Step{SQL: "urgent_checks", Write: true},
		dbtest.Step{SQL: "node_time_health", Write: true},
		dbtest.Step{SQL: `DELETE FROM "nodes"`, Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	if err := NewService(db).Delete(context.Background(), id); err != nil {
		t.Fatal(err)
	}
}
