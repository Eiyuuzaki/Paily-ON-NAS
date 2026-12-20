package source

import (
	"context"
	"errors"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestFailedDailyUsagePreservesCumulativeBaseline(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{SQL: "BEGIN", Write: true}, dbtest.Step{SQL: "sources", Columns: "upload download total", Rows: []dbtest.Row{{int64(3), int64(1), int64(0)}}}, dbtest.Step{SQL: "source_traffic_daily", Err: dbtest.ErrRead}, dbtest.Step{SQL: "ROLLBACK", Write: true})
	err := NewService(db, NoopCleanup{}).UpdateUsage(context.Background(), uuid.New(), 7, 10, 0, 0)
	if !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("ledger failure was lost: %v", err)
	}
}

func TestUpdateUsageNegativeValuesReturnInvalidUsage(t *testing.T) {
	tests := []struct {
		name     string
		upload   int64
		download int64
		total    int64
		expire   int64
	}{
		{name: "upload", upload: -1},
		{name: "download", download: -1},
		{name: "total", total: -1},
		{name: "expire", expire: -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := dbtest.Open(t)
			err := NewService(db, NoopCleanup{}).UpdateUsage(
				context.Background(), uuid.New(),
				tt.upload, tt.download, tt.total, tt.expire,
			)
			if !errors.Is(err, ErrInvalidUsage) {
				t.Fatalf("expected ErrInvalidUsage, got %v", err)
			}
		})
	}
}

func TestUpdateUsageCorruptBaselineSelfHeals(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "sources",
			Columns: "upload download total expire",
			Rows: []dbtest.Row{{
				int64(-1), int64(0), int64(0), int64(0),
			}},
		},
		dbtest.Step{
			SQL: "source_traffic_daily",
			Check: func(sql string) {
				if !strings.Contains(sql, "INSERT") {
					t.Fatalf("expected ledger INSERT, got %q", sql)
				}
			},
		},
		dbtest.Step{SQL: `UPDATE "sources"`, Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	// F1-8: the corrupt stored baseline is discarded, the report becomes
	// the new baseline, and today's ledger takes the full cumulative value.
	err := NewService(db, NoopCleanup{}).UpdateUsage(
		context.Background(), uuid.New(), 7, 10, 0, 0,
	)
	if err != nil {
		t.Fatalf("corrupt baseline should self-heal, got %v", err)
	}
}

func TestUpdateUsageMissingSourceReturnsSourceDeleted(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "sources",
			Columns: "upload download total expire",
			Rows:    []dbtest.Row{},
		},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)

	err := NewService(db, NoopCleanup{}).UpdateUsage(
		context.Background(), uuid.New(), 7, 10, 0, 0,
	)
	if !errors.Is(err, ErrSourceDeleted) {
		t.Fatalf("expected ErrSourceDeleted, got %v", err)
	}
}
