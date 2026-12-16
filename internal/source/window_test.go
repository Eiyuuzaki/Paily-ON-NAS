package source

import (
	"context"
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestSourceNotDeclaredDeadWhenWindowUnavailable(t *testing.T) {
	id := uuid.New()
	for name, decide := range map[string]func(context.Context, *gorm.DB, uuid.UUID) (bool, error){
		"fetch": CheckFetchDead,
		"nodes": CheckNodeDead,
	} {
		t.Run(name, func(t *testing.T) {
			db := dbtest.Open(t,
				dbtest.Step{SQL: "sources", Columns: "id type status", Rows: []dbtest.Row{{id.String(), "subscribe", "active"}}},
				dbtest.Step{SQL: "configs", Err: dbtest.ErrRead})
			if dead, err := decide(context.Background(), db, id); dead || !errors.Is(err, dbtest.ErrRead) {
				t.Fatalf("window lookup failed: dead=%t err=%v", dead, err)
			}
		})
	}
}
