package node

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

// F1-16: an archived tombstone must not be refreshed or re-mapped; the
// scripted driver fails on any UPDATE/INSERT, proving neither happened.
func TestUpsertOneRefusesArchivedTombstone(t *testing.T) {
	existingID := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "nodes",
			Columns: "id archived_at",
			Rows:    []dbtest.Row{{existingID.String(), time.Now()}},
			Check: func(sql string) {
				if !strings.Contains(sql, "FOR SHARE") || strings.Contains(sql, "KEY SHARE") {
					t.Fatalf("lookup SQL missing FOR SHARE (R11/A11): %q", sql)
				}
			},
		},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)

	u := &UpsertService{db: db}
	p := parsedNode{
		hash:     "hash-existing",
		protocol: "http",
		server:   "example.com",
		port:     443,
		rawJSON:  []byte(`{"type":"http","server":"example.com","port":443}`),
	}

	id, err := u.upsertOne(context.Background(), uuid.New(), p)
	if !errors.Is(err, errNodeRetired) {
		t.Fatalf("upsertOne() error = %v, want errNodeRetired", err)
	}
	if id != uuid.Nil {
		t.Fatalf("upsertOne() id = %s, want uuid.Nil", id)
	}
}

func TestEnsureMappingAfterConflictRefusesArchivedTombstone(t *testing.T) {
	existingID := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "nodes",
			Columns: "id archived_at",
			Rows:    []dbtest.Row{{existingID.String(), time.Now()}},
			Check: func(sql string) {
				if !strings.Contains(sql, "FOR SHARE") || strings.Contains(sql, "KEY SHARE") {
					t.Fatalf("lookup SQL missing FOR SHARE (R11/A11): %q", sql)
				}
			},
		},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)

	u := &UpsertService{db: db}
	_, err := u.ensureMappingAfterConflict(context.Background(), uuid.New(), "hash-existing")
	if !errors.Is(err, errNodeRetired) {
		t.Fatalf("ensureMappingAfterConflict() error = %v, want errNodeRetired", err)
	}
}

func TestUpsertOneRefreshGuardsArchived(t *testing.T) {
	existingID := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "nodes",
			Columns: "id archived_at",
			Rows:    []dbtest.Row{{existingID.String(), nil}},
			Check: func(sql string) {
				if !strings.Contains(sql, "FOR SHARE") || strings.Contains(sql, "KEY SHARE") {
					t.Fatalf("lookup SQL missing FOR SHARE (R11/A11): %q", sql)
				}
			},
		},
		dbtest.Step{
			SQL:   `UPDATE "nodes"`,
			Write: true,
			Check: func(sql string) {
				if !strings.Contains(sql, "archived_at IS NULL") {
					t.Fatalf("refresh SQL missing archived guard: %q", sql)
				}
			},
		},
		dbtest.Step{SQL: "node_sources", Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	u := &UpsertService{db: db}
	p := parsedNode{
		hash:     "hash-existing",
		protocol: "http",
		server:   "example.com",
		port:     443,
		rawJSON:  []byte(`{"type":"http","server":"example.com","port":443}`),
	}

	id, err := u.upsertOne(context.Background(), uuid.New(), p)
	if err != nil {
		t.Fatalf("upsertOne() error = %v, want nil", err)
	}
	if id != existingID {
		t.Fatalf("upsertOne() id = %s, want %s", id, existingID)
	}
}
