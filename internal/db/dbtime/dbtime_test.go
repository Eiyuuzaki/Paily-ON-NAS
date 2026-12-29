package dbtime

import (
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestSQLiteInstants(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	defer pool.Close()
	base := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	for _, n := range []int{0, 1, 17, 9000, 123456789, 900000000, 999999999} {
		for _, offset := range []int{0, 330, -600} {
			at := base.Add(time.Duration(n)).In(time.FixedZone("test", offset*60))
			for _, input := range []any{at, at.Format(time.RFC3339Nano), at.UTC().Format("2006-01-02 15:04:05.999999999")} {
				var got string
				if err := db.Raw("SELECT "+Column(db, "stamp")+" FROM (SELECT ? AS stamp)", input).Row().Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != Value(db, at) {
					t.Fatalf("offset=%d nanos=%d input type=%T got=%s want=%s", offset, n, input, got, Value(db, at))
				}
			}
		}
	}
}
