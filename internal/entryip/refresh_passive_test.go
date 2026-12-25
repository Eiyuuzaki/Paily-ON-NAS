package entryip

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// Audit2 Astra-06: non-boolean path_ok values must not abort the refresh;
// guard the boolean cast with a JSON type check.
func TestRefreshPassiveGuardsPathOKCast(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "FROM latest",
			Columns: "server rtt_ms samples success",
			Rows: []dbtest.Row{
				{"104.19.0.1", float64(42), int64(3), float64(1)},
				{"relay.example.com", float64(10), int64(1), float64(0)},
			},
			Check: func(query string) {
				if !strings.Contains(query, "jsonb_typeof(paily_safe_jsonb(metadata) -> 'path_ok') = 'boolean'") {
					t.Fatalf("passive refresh did not guard path_ok boolean cast: %s", query)
				}
				if strings.Contains(query, "COALESCE((paily_safe_jsonb(metadata) ->> 'path_ok')::boolean") {
					t.Fatalf("passive refresh retained unguarded path_ok boolean cast: %s", query)
				}
			},
		},
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:   "INSERT INTO entry_ips",
			Write: true,
		},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	n, err := RefreshPassive(context.Background(), db, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("RefreshPassive upserted %d rows, want 1", n)
	}
}
