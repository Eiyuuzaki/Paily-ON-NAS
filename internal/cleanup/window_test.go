package cleanup

import (
	"context"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

func TestCleanupStopsBeforePruningWhenWindowsUnavailable(t *testing.T) {
	for _, step := range []dbtest.Step{
		{SQL: "configs", Err: dbtest.ErrRead},
		{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{{"node_dead_window_days", "-1"}}},
		{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{{"node_exhausted_min_checks", "invalid"}}},
	} {
		if _, err := doCleanup(context.Background(), dbtest.Open(t, step), nil, nil); err == nil {
			t.Fatal("cleanup accepted unsafe retention settings")
		}
	}
}
