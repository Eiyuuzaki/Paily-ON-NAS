package node

import (
	"context"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestUpsertOneFallsBackAfterZeroRowUpdate(t *testing.T) {
	sourceID := uuid.New()
	existingID := uuid.New()
	p := parsedNode{
		hash:     "hash-existing",
		protocol: "http",
		server:   "example.com",
		port:     443,
		rawJSON:  []byte(`{"type":"http","server":"example.com","port":443}`),
	}

	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "nodes",
			Columns: "id",
			Rows:    []dbtest.Row{{existingID.String()}},
			Check: func(sql string) {
				if !strings.Contains(strings.ToUpper(sql), "FOR SHARE") || strings.Contains(strings.ToUpper(sql), "KEY SHARE") {
					t.Fatalf("upsert did not lock existing node with FOR SHARE (R11/A11): %s", sql)
				}
			},
		},
		dbtest.Step{SQL: `UPDATE "nodes"`, Write: true, NoMatch: true},
		dbtest.Step{SQL: `INSERT INTO "nodes"`, Write: true},
		dbtest.Step{SQL: "node_sources", Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	id, err := NewUpsertService(db).upsertOne(context.Background(), sourceID, p)
	if err != nil {
		t.Fatal(err)
	}
	if id == uuid.Nil || id == existingID {
		t.Fatalf("zero-row update did not create a replacement node: %s", id)
	}
}
