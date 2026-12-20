package source

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestAddFetchHistoryReturnsErrSourceDeleted(t *testing.T) {
	sourceID := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "sources",
			Columns: "id",
			Check: func(sql string) {
				if !strings.Contains(strings.ToUpper(sql), "FOR KEY SHARE") {
					t.Fatalf("history insert did not lock source with KEY SHARE: %s", sql)
				}
			},
		},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)

	err := NewService(db, nil).AddFetchHistory(
		context.Background(), sourceID, true, 1, uuid.New(),
	)
	if !errors.Is(err, ErrSourceDeleted) {
		t.Fatalf("expected ErrSourceDeleted, got %v", err)
	}
}

func TestAddFetchHistoryWritesAfterParentLock(t *testing.T) {
	sourceID := uuid.New()
	inboxID := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "sources",
			Columns: "id",
			Rows:    []dbtest.Row{{sourceID.String()}},
			Check: func(sql string) {
				if !strings.Contains(strings.ToUpper(sql), "FOR KEY SHARE") {
					t.Fatalf("history insert did not lock source with KEY SHARE: %s", sql)
				}
			},
		},
		dbtest.Step{SQL: "source_fetch_histories", Columns: "id", Rows: []dbtest.Row{{int64(1)}}},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	if err := NewService(db, nil).AddFetchHistory(
		context.Background(), sourceID, true, 1, inboxID,
	); err != nil {
		t.Fatal(err)
	}
}

func TestSourceDeleteRetainsDailyTrafficAfterLockingParent(t *testing.T) {
	sourceID := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "sources",
			Columns: "id",
			Rows:    []dbtest.Row{{sourceID.String()}},
			Check: func(sql string) {
				if !strings.Contains(strings.ToUpper(sql), "FOR UPDATE") {
					t.Fatalf("source delete did not lock parent row: %s", sql)
				}
			},
		},
		dbtest.Step{SQL: "source_fetch_histories", Write: true},
		// No source_traffic_daily step: the usage ledger is retained and
		// labeled source_deleted by the traffic endpoint (friend item 21).
		dbtest.Step{SQL: "sources", Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	if err := NewService(db, NoopCleanup{}).Delete(context.Background(), sourceID); err != nil {
		t.Fatal(err)
	}
}
