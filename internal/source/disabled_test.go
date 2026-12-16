package source

import (
	"context"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestZeroWindowNeverCondemnsSource(t *testing.T) {
	for key, decide := range map[string]func(context.Context, *gorm.DB, uuid.UUID) (bool, error){"fetch_dead_window_days": CheckFetchDead, "node_dead_window_days": CheckNodeDead} {
		t.Run(key, func(t *testing.T) {
			id := uuid.New()
			db := dbtest.Open(t, dbtest.Step{SQL: "sources", Columns: "id type status", Rows: []dbtest.Row{{id.String(), "subscribe", "active"}}}, dbtest.Step{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{{key, "0"}}})
			if dead, err := decide(context.Background(), db, id); err != nil || dead {
				t.Fatalf("disabled window: dead=%t err=%v", dead, err)
			}
		})
	}
}
