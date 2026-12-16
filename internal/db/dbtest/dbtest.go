// Package dbtest supplies scripted database/sql responses for offline failure
// tests. GORM still builds and scans the query; no SQL server or CGO is needed.
package dbtest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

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
func (s *script) Commit() error                       { return s.next("COMMIT", true).Err }
func (s *script) Rollback() error                     { return s.next("ROLLBACK", true).Err }
func (s *script) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }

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
				if args[i].Value != want {
					s.t.Errorf("%s: unexpected parameter %d", step.SQL, i)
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
	return &rows{columns: strings.Fields(step.Columns), values: step.Rows}, nil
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
