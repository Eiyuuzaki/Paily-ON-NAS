package db

import (
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
)

// An unknown database.type must fail at startup with a message naming the
// accepted values.
//
// The production binary is built with CGO_ENABLED=0, which compiles go-sqlite3
// into a stub. Before this check, a mistyped type ("postgresql", "pg", empty)
// fell through to the sqlite branch and surfaced as
//
//	go-sqlite3 requires cgo to work. This is a stub
//
// from the first query — an error pointing at a driver the deployment never
// uses, while the real mistake was one character in a config file.
func TestInitRejectsUnknownDatabaseType(t *testing.T) {
	cases := []struct {
		name     string
		dbType   string
		wantHint bool
	}{
		{"misspelled postgres", "postgresql", true},
		{"short form", "pg", true},
		{"empty", "", true},
		{"case matters", "Postgres", true},
	}
	for _, c := range cases {
		cfg := &config.Config{}
		cfg.Database.Type = c.dbType
		cfg.Database.DSN = "host=127.0.0.1 user=x dbname=x"

		_, err := Init(cfg)
		if err == nil {
			t.Errorf("%s: Init accepted database.type %q, want an error", c.name, c.dbType)
			continue
		}
		if !strings.Contains(err.Error(), "unsupported database.type") {
			t.Errorf("%s: error = %q, want it to mention unsupported database.type", c.name, err)
		}
		// The hint must name both accepted values, otherwise the operator still
		// has to read the source to find out what is valid.
		if !strings.Contains(err.Error(), "postgres") || !strings.Contains(err.Error(), "sqlite") {
			t.Errorf("%s: error = %q, want it to name postgres and sqlite", c.name, err)
		}
	}
}
