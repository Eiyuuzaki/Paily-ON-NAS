package dbtest

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"
	"time"
)

// Audit 10-6: []byte parameters compare without panicking.
func TestEqualValue(t *testing.T) {
	instant := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		got, want driver.Value
		equal     bool
	}{
		{"bytes", []byte("example"), []byte("example"), true},
		{"different bytes", []byte("example"), []byte("other"), false},
		{"bytes type", "example", []byte("example"), false},
		{"same instant", instant.In(time.FixedZone("example", 3600)), instant, true},
		{"different instant", instant.Add(time.Second), instant, false},
		{"nil", nil, nil, true},
		{"numeric type", int64(1), float64(1), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := equalValue(tt.got, tt.want); got != tt.equal {
				t.Fatalf("equalValue(%T, %T) = %v, want %v", tt.got, tt.want, got, tt.equal)
			}
		})
	}
}

type fixtureReporter struct {
	testing.TB
	errors int
}

func (r *fixtureReporter) Errorf(string, ...any) { r.errors++ }

// Audit 10-7: a fixture row whose width disagrees with the column list
// fails the fixture instead of being silently truncated.
func TestQueryContextColumnCount(t *testing.T) {
	for _, width := range []int{0, 1, 3} {
		reporter := &fixtureReporter{TB: t}
		s := &script{
			t:     reporter,
			steps: []Step{{SQL: "SELECT", Columns: "a b", Rows: []Row{make(Row, width)}}},
		}
		rows, err := s.QueryContext(context.Background(), "SELECT", nil)
		if rows != nil || !errors.Is(err, ErrRead) || reporter.errors != 1 {
			t.Fatalf("width %d: rows=%v, err=%v, diagnostics=%d", width, rows, err, reporter.errors)
		}
	}
}
