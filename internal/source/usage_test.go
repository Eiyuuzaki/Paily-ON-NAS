package source

import (
	"context"
	"errors"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
	"testing"
)

func TestFailedDailyUsagePreservesCumulativeBaseline(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{SQL: "BEGIN", Write: true}, dbtest.Step{SQL: "sources", Columns: "upload download total", Rows: []dbtest.Row{{int64(3), int64(1), int64(0)}}}, dbtest.Step{SQL: "source_traffic_daily", Err: dbtest.ErrRead}, dbtest.Step{SQL: "ROLLBACK", Write: true})
	err := NewService(db, NoopCleanup{}).UpdateUsage(context.Background(), uuid.New(), 7, 10, 0, 0)
	if !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("ledger failure was lost: %v", err)
	}
}
