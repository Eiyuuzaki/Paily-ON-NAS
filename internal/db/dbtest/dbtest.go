// Package dbtest supplies scripted database/sql responses for offline failure
// tests. GORM still builds and scans the query; no SQL server or CGO is needed.
package dbtest

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var ErrRead = errors.New("database unavailable (fixture)")

type Row = []driver.Value

type Step struct {
	SQL     string
	Columns string
	Rows    []Row
	Write   bool
	NoMatch bool           // simulate a lost compare-and-swap
	Args    []driver.Value // optional expected bind values
	Check   func(string)   // optional query contract
	Err     error
}

// Open rejects extra reads and writes, including side effects after an error.
func Open(t testing.TB, steps ...Step) *gorm.DB {
	t.Helper()
	s := &script{t: t, steps: steps}
	pool := sql.OpenDB(s)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() {
		pool.Close()
		if len(s.steps) != 0 {
			t.Errorf("missing database operation: %s", s.steps[0].SQL)
		}
	})
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{
		Logger: logger.Discard, SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

type script struct {
	t     testing.TB
	steps []Step
}

func (s *script) Driver() driver.Driver                        { return s }
func (s *script) Open(string) (driver.Conn, error)             { return s, nil }
func (s *script) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (s *script) Close() error                                 { return nil }
func (s *script) Begin() (driver.Tx, error) {
	if err := s.next("BEGIN", true).Err; err != nil {
		return nil, err
	}
	return s, nil
}

// BeginTx accepts any isolation level / read-only flag: scripted tests
// for snapshot reads (cache rebuild, distribution) open repeatable-read
// read-only transactions, and database/sql rejects non-default levels
// before reaching Begin when the driver lacks ConnBeginTx.
func (s *script) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	return s.Begin()
}
func (s *script) Commit() error                       { return s.next("COMMIT", true).Err }
func (s *script) Rollback() error                     { return s.next("ROLLBACK", true).Err }
func (s *script) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }

// equalValue compares driver values without the panic a bare != raises on
// []byte operands (audit 10-6).
func equalValue(got, want driver.Value) bool {
	switch want := want.(type) {
	case []byte:
		value, ok := got.([]byte)
		return ok && bytes.Equal(value, want)
	case time.Time:
		value, ok := got.(time.Time)
		return ok && value.Equal(want)
	default:
		return reflect.DeepEqual(got, want)
	}
}

func (s *script) next(query string, write bool, args ...driver.NamedValue) Step {
	if len(s.steps) == 0 {
		s.t.Errorf("unexpected database operation: %.100s", query)
		return Step{Err: ErrRead}
	}
	step := s.steps[0]
	s.steps = s.steps[1:]
	if step.Write != write || !strings.Contains(query, step.SQL) {
		s.t.Errorf("expected %q (write=%v), got %.100s (write=%v)", step.SQL, step.Write, query, write)
		return Step{Err: ErrRead}
	}
	if step.Check != nil {
		step.Check(query)
	}
	if step.Args != nil {
		if len(step.Args) != len(args) {
			s.t.Errorf("%s: got %d parameters, expected %d", step.SQL, len(args), len(step.Args))
		} else {
			for i, want := range step.Args {
				if !equalValue(args[i].Value, want) {
					s.t.Errorf("%s: unexpected parameter %d: got %T (%v), want %T (%v)", step.SQL, i+1, args[i].Value, args[i].Value, want, want)
				}
			}
		}
	}
	return step
}

func (s *script) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	step := s.next(query, false, args...)
	if step.Err != nil {
		return nil, step.Err
	}
	// A fixture row whose width disagrees with the column list would be
	// silently truncated (or padded with the previous row's values) by
	// rows.Next; fail the fixture instead (audit 10-7).
	columns := strings.Fields(step.Columns)
	for i, row := range step.Rows {
		if len(row) != len(columns) {
			s.t.Errorf("%s: row %d has %d values, expected %d columns", step.SQL, i+1, len(row), len(columns))
			return nil, ErrRead
		}
	}
	return &rows{columns: columns, values: step.Rows}, nil
}

func (s *script) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	step := s.next(query, true, args...)
	if step.NoMatch {
		return driver.RowsAffected(0), step.Err
	}
	return driver.RowsAffected(1), step.Err
}

type rows struct {
	columns []string
	values  []Row
}

func (r *rows) Columns() []string { return r.columns }
func (r *rows) Close() error      { return nil }
func (r *rows) Next(dest []driver.Value) error {
	if len(r.values) == 0 {
		return io.EOF
	}
	copy(dest, r.values[0])
	r.values = r.values[1:]
	return nil
}
