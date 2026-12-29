// Package dbtime compares instants in queries shared by PostgreSQL and SQLite.
package dbtime

import (
	"strings"
	"time"

	"gorm.io/gorm"
)

const layout = "2006-01-02 15:04:05.000000000"

// Column returns a sortable SQL expression for a hard-coded timestamp column.
// Keep PostgreSQL's native indexed comparison. The SQLite driver stores text
// with variable fractional digits and offsets. Convert whole seconds to UTC
// and append the original fraction separately: SQLite's julianday rounds to
// milliseconds, losing the order of closely spaced writes.
func Column(db *gorm.DB, name string) string {
	return ColumnSQL(db.Dialector.Name(), name)
}

// ColumnSQL also works in query builders that only receive the dialect.
func ColumnSQL(dialect, name string) string {
	if dialect != "sqlite" {
		return name
	}
	const key = `(datetime(substr(@ts,1,19) ||
		CASE WHEN substr(@ts,-6,1) IN ('+','-') THEN substr(@ts,-6) ELSE '' END)
		|| printf('.%09d', CASE WHEN substr(@ts,20,1)='.'
			THEN round(CAST(substr(@ts,20) AS REAL)*1000000000) ELSE 0 END))`
	return strings.ReplaceAll(key, "@ts", name)
}

// Latest orders history rows by instant with a deterministic ID tie-break.
// Use it for queries on one table, with a hard-coded timestamp column.
func Latest(db *gorm.DB, name string) string {
	return Column(db, name) + " DESC, id DESC"
}

// Value is the matching bound argument for Column.
func Value(db *gorm.DB, t time.Time) any {
	if db.Dialector.Name() == "sqlite" {
		return t.UTC().Format(layout)
	}
	return t
}
