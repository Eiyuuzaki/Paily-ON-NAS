package source

import (
	"context"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

// Audit 9-6: a stale report (cumulative values went backwards within the
// same billing period) is ignored entirely — no baseline overwrite, no
// ledger write.
func TestUpdateUsageIgnoresStaleReport(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "sources", Columns: "upload download total expire", Rows: []dbtest.Row{{int64(200), int64(100), int64(1000), int64(5000)}}},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)
	if err := NewService(db, NoopCleanup{}).UpdateUsage(context.Background(), uuid.New(), "", 150, 100, 1000, 5000); err != nil {
		t.Fatal(err)
	}
}

// Audit 9-6: a larger expire starts a new billing period; the full
// cumulative value is billed as this period's usage.
func TestUpdateUsageBillsResetPeriod(t *testing.T) {
	var dailyArgs []any
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "sources", Columns: "upload download total expire", Rows: []dbtest.Row{{int64(200), int64(100), int64(1000), int64(5000)}}},
		dbtest.Step{SQL: `UPDATE "sources"`, Write: true},
		dbtest.Step{SQL: "source_traffic_daily", Columns: "upload download", Rows: []dbtest.Row{{int64(50), int64(30)}}, Check: func(q string) { dailyArgs = append(dailyArgs, q) }},
		dbtest.Step{SQL: `UPDATE "sources"`, Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)
	if err := NewService(db, NoopCleanup{}).UpdateUsage(context.Background(), uuid.New(), "", 50, 30, 1000, 9000); err != nil {
		t.Fatal(err)
	}
	if len(dailyArgs) != 1 {
		t.Fatalf("daily ledger writes = %d, want 1", len(dailyArgs))
	}
}

// Verify 9-S07: negative usage values are rejected before any DB work.
func TestUpdateUsageRejectsNegative(t *testing.T) {
	db := dbtest.Open(t)
	if err := NewService(db, NoopCleanup{}).UpdateUsage(context.Background(), uuid.New(), "", -1, 0, 0, 0); err == nil {
		t.Fatal("negative upload accepted")
	}
}
