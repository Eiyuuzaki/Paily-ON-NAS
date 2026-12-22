package source

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

const sourceCols = "id type identifier info content content_hash status ignore_dead origin priority upload download total expire created_at updated_at"

// Verify V-sources: losing the insert race against the (type,
// content_hash) unique index returns the winner as "already existed"
// instead of surfacing the violation.
func TestCreateRechecksAfterUniqueConflict(t *testing.T) {
	content := "https://example.invalid/feed"
	hash := model.ContentHashFor(content)
	existingID := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "sources", Columns: sourceCols},
		dbtest.Step{SQL: `INSERT INTO "sources"`, Write: true, Err: errors.New("duplicate key value violates unique constraint")},
		dbtest.Step{SQL: "sources", Columns: sourceCols, Rows: []dbtest.Row{
			{existingID.String(), "subscribe", "", "", content, hash, "active", false, "free-list", int64(0), int64(0), int64(0), int64(0), int64(0), nil, nil},
		}},
	)
	src, existed, err := NewService(db, nil).Create(context.Background(), "subscribe", "", "", content)
	if err != nil {
		t.Fatal(err)
	}
	if !existed || src.ID != existingID {
		t.Fatalf("existed=%v id=%v, want true/%v", existed, src.ID, existingID)
	}
}

func TestCreateFreshSource(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{SQL: "sources", Columns: sourceCols},
		dbtest.Step{SQL: `INSERT INTO "sources"`, Write: true},
	)
	src, existed, err := NewService(db, nil).Create(context.Background(), "node", "", "", "example-node-content")
	if err != nil {
		t.Fatal(err)
	}
	if existed {
		t.Fatal("fresh create reported existed")
	}
	if src.ContentHash != model.ContentHashFor("example-node-content") {
		t.Fatalf("content hash = %q", src.ContentHash)
	}
}

// Cross-review P2-7: Update rejects empty content (Create always did) and
// reports a duplicate-content edit as a conflict instead of a 500.
func TestUpdateRejectsEmptyContent(t *testing.T) {
	id := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "sources",
			Columns: sourceCols,
			Rows: []dbtest.Row{
				{id.String(), "subscribe", "", "", "https://example.invalid/feed", "hash", "active", false, "free-list", int64(0), int64(0), int64(0), int64(0), int64(0), nil, nil},
			},
		},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)
	empty := ""
	_, err := NewService(db, nil).Update(context.Background(), id, nil, nil, &empty, nil)
	if !errors.Is(err, ErrEmptyContent) {
		t.Fatalf("Update() error = %v, want %v", err, ErrEmptyContent)
	}
}

func TestUpdateContentConflict(t *testing.T) {
	id := uuid.New()
	content := "https://example.invalid/feed"
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "sources",
			Columns: sourceCols,
			Rows: []dbtest.Row{
				{id.String(), "subscribe", "", "", "https://example.invalid/other", "otherhash", "active", false, "free-list", int64(0), int64(0), int64(0), int64(0), int64(0), nil, nil},
			},
		},
		dbtest.Step{
			SQL:     "content_hash",
			Columns: "count",
			Rows:    []dbtest.Row{{int64(1)}},
			Args:    []driver.Value{"subscribe", model.ContentHashFor(content), id.String(), content},
			Check: func(query string) {
				for _, required := range []string{
					"type = $1", "content_hash = $2", "id <> $3", "content = $4",
				} {
					if !strings.Contains(query, required) {
						t.Errorf("content conflict lookup missing %q predicate: %s", required, query)
					}
				}
			},
		},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)
	_, err := NewService(db, nil).Update(context.Background(), id, nil, nil, &content, nil)
	if !errors.Is(err, ErrContentConflict) {
		t.Fatalf("Update() error = %v, want %v", err, ErrContentConflict)
	}
}
