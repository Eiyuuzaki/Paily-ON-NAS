package checker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// legacyRegionDB builds a nodes table in the pre-tightening shape:
// region_source nullable, so a legacy row can carry NULL (R11 B-3).
func legacyRegionDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.Exec(`CREATE TABLE nodes (
		id TEXT PRIMARY KEY,
		raw TEXT NOT NULL DEFAULT '{}',
		server TEXT NOT NULL DEFAULT '',
		port INTEGER NOT NULL DEFAULT 0,
		protocol TEXT NOT NULL DEFAULT '',
		region TEXT,
		region_source TEXT,
		region_checked_at DATETIME,
		archived_at DATETIME,
		updated_at DATETIME
	)`).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func insertLegacyNode(t *testing.T, db *gorm.DB, id uuid.UUID, region, source any, checkedAt any) {
	t.Helper()
	err := db.Exec(
		`INSERT INTO nodes (id, raw, server, port, protocol, region, region_source, region_checked_at)
		 VALUES (?, ?, ?, 443, 'vless', ?, ?, ?)`,
		id.String(),
		`{"server":"192.0.2.1","servername":"node.example"}`,
		"192.0.2.1",
		region, source, checkedAt,
	).Error
	if err != nil {
		t.Fatal(err)
	}
}

type legacyRegionRow struct {
	Region string
	Source string
}

func readLegacyNode(t *testing.T, db *gorm.DB, id uuid.UUID) legacyRegionRow {
	t.Helper()
	var row legacyRegionRow
	err := db.Raw(
		`SELECT COALESCE(region,'') AS region, COALESCE(region_source,'') AS source FROM nodes WHERE id = ?`,
		id.String(),
	).Scan(&row).Error
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// R11 B-3: a NULL region_source legacy row must not abort the whole
// region batch; the update lands and stamps a real source.
func TestApplyRegionUpdatesToleratesNullRegionSource(t *testing.T) {
	db := legacyRegionDB(t)
	id := uuid.New()
	insertLegacyNode(t, db, id, nil, nil, nil)

	h := NewHandler(db, nil, nil, nil, nil, nil)
	measuredAt := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	err := h.applyRegionUpdates(
		context.Background(),
		map[uuid.UUID]string{id: "HK"},
		map[uuid.UUID]string{id: "native_egress"},
		map[uuid.UUID]time.Time{id: measuredAt},
		measuredAt,
		nil,
	)
	if err != nil {
		t.Fatalf("applyRegionUpdates with NULL region_source: %v", err)
	}
	if row := readLegacyNode(t, db, id); row.Region != "HK" || row.Source != "native_egress" {
		t.Fatalf("node after update = %+v, want HK/native_egress", row)
	}
}

// R11 B-4: the UPDATE predicate re-checks rank/freshness against the
// row at write time, so a weaker or older observation that passed a
// stale snapshot check still cannot overwrite stronger/newer evidence.
// Exercised directly because the Go-side snapshot check would filter
// these writes before the UPDATE in a single-threaded call.
func TestRegionWritePredicateBlocksWeakerOrOlderWrite(t *testing.T) {
	db := legacyRegionDB(t)
	stronger := uuid.New()  // native_egress, newer
	weaker := uuid.New()    // legacy_egress, older
	staleColo := uuid.New() // entry_colo on a non-Worker SNI: rank 0
	newer := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	older := newer.Add(-time.Hour)
	insertLegacyNode(t, db, stronger, "HK", "native_egress", newer)
	insertLegacyNode(t, db, weaker, "US", "legacy_egress", older)
	insertLegacyNode(t, db, staleColo, "JP", "entry_colo", newer)

	write := func(id uuid.UUID, stale bool, source string, at time.Time) int64 {
		predicate, args := regionWritePredicate(stale, source, at)
		full := []any{"SG", source, at, id.String()}
		full = append(full, args...)
		res := db.Exec(
			`UPDATE nodes SET region = ?, region_source = ?, region_checked_at = ? WHERE id = ?`+predicate,
			full...,
		)
		if res.Error != nil {
			t.Fatal(res.Error)
		}
		return res.RowsAffected
	}

	// Weaker rank loses even when fresher.
	if n := write(stronger, false, "legacy_egress", newer.Add(time.Hour)); n != 0 {
		t.Fatalf("weaker write affected %d rows, want 0", n)
	}
	// Equal rank, older measurement loses.
	if n := write(stronger, false, "native_egress", older); n != 0 {
		t.Fatalf("older equal-rank write affected %d rows, want 0", n)
	}
	// Stronger rank wins over weaker stored evidence.
	if n := write(weaker, false, "native_egress", older); n != 1 {
		t.Fatalf("stronger write affected %d rows, want 1", n)
	}
	// A stale entry_colo label (non-Worker SNI) ranks zero, so a native
	// correction still lands; the same label on a Worker SNI would
	// outrank it.
	if n := write(staleColo, true, "native_egress", older); n != 1 {
		t.Fatalf("native correction of stale entry_colo affected %d rows, want 1", n)
	}
	if row := readLegacyNode(t, db, stronger); row.Region != "HK" || row.Source != "native_egress" {
		t.Fatalf("stronger node was overwritten: %+v", row)
	}
}

// R11 B-5: sibling propagation chunks the keep list at 5000 IDs, so a
// backend with more siblings than that issues multiple UPDATEs instead
// of one statement over the bind-parameter limit.
func TestSiblingPropagationChunksKeepList(t *testing.T) {
	measuredID := uuid.New()
	measuredAt := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	siblingRows := make([]dbtest.Row, 0, 5001)
	for i := 0; i < 5001; i++ {
		siblingRows = append(siblingRows, dbtest.Row{
			uuid.NewString(), "node.example", int64(443), "vless", "", nil,
		})
	}

	db := dbtest.Open(t,
		dbtest.Step{
			SQL: "COALESCE(nullif(paily_safe_jsonb(raw)", Columns: "id raw_server sni port protocol",
			Rows: []dbtest.Row{{measuredID.String(), "192.0.2.1", "node.example", int64(443), "vless"}},
		},
		dbtest.Step{
			SQL: "region_checked_at AS checked_at", Columns: "id source checked_at",
			Rows: []dbtest.Row{{measuredID.String(), "", nil}},
		},
		dbtest.Step{SQL: "UPDATE nodes", Write: true}, // measured node
		dbtest.Step{
			SQL: "coalesce(nullif(paily_safe_jsonb(raw)", Columns: "id sni port protocol region_source region_checked_at",
			Rows: siblingRows,
		},
		dbtest.Step{ // sibling chunk 1: 5000 IDs
			SQL: "UPDATE nodes", Write: true,
			Check: func(query string) {
				// The postgres dialect rewrites ? placeholders to $n.
				if got := strings.Count(query, "$"); got < 5000 {
					t.Errorf("first sibling chunk binds %d placeholders, want >= 5000", got)
				}
			},
		},
		dbtest.Step{SQL: "UPDATE nodes", Write: true}, // sibling chunk 2: 1 ID
	)

	h := NewHandler(db, nil, nil, nil, nil, nil)
	err := h.applyRegionUpdates(
		context.Background(),
		map[uuid.UUID]string{measuredID: "HK"},
		map[uuid.UUID]string{measuredID: "native_egress"},
		map[uuid.UUID]time.Time{measuredID: measuredAt},
		measuredAt,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
}
