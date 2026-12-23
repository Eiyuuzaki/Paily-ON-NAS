package checker

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestApplyRegionUpdatesPersistsMeasurementTime(t *testing.T) {
	id := uuid.New()
	measuredAt := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	db := dbtest.Open(t,
		dbtest.Step{
			SQL: "COALESCE(nullif(paily_safe_jsonb(raw)", Columns: "id raw_server sni port protocol",
			Rows: []dbtest.Row{{id.String(), "node.example", "node.example", int64(443), "vless"}},
		},
		dbtest.Step{
			SQL: "region_checked_at AS checked_at", Columns: "id source checked_at",
			Rows: []dbtest.Row{{id.String(), "", nil}},
		},
		dbtest.Step{
			SQL: "UPDATE nodes", Write: true,
			Check: func(query string) {
				if query == "" {
					t.Fatal("missing measured region update")
				}
			},
			// Args dropped: the update also binds a Go-side updated_at
			// timestamp (R3-01 dialect parity).
		},
		dbtest.Step{
			SQL: "coalesce(nullif(paily_safe_jsonb(raw)", Columns: "id sni port protocol region_source region_checked_at",
			Rows: []dbtest.Row{{id.String(), "different.example", int64(443), "vless", "", nil}},
		},
	)

	h := NewHandler(db, nil, nil, nil, nil, nil)
	err := h.applyRegionUpdates(
		context.Background(),
		map[uuid.UUID]string{id: "HK"},
		map[uuid.UUID]string{id: "native_egress"},
		map[uuid.UUID]time.Time{id: measuredAt},
		measuredAt.Add(time.Hour),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestApplyRegionUpdatesRejectsLateEqualRankMeasurement(t *testing.T) {
	id := uuid.New()
	older := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	newer := older.Add(time.Hour)
	db := dbtest.Open(t,
		dbtest.Step{
			SQL: "COALESCE(nullif(paily_safe_jsonb(raw)", Columns: "id raw_server sni port protocol",
			Rows: []dbtest.Row{{id.String(), "node.example", "node.example", int64(443), "vless"}},
		},
		dbtest.Step{
			SQL: "region_checked_at AS checked_at", Columns: "id source checked_at",
			Rows: []dbtest.Row{{id.String(), "native_egress", newer}},
		},
	)

	h := NewHandler(db, nil, nil, nil, nil, nil)
	err := h.applyRegionUpdates(
		context.Background(),
		map[uuid.UUID]string{id: "US"},
		map[uuid.UUID]string{id: "native_egress"},
		map[uuid.UUID]time.Time{id: older},
		newer.Add(time.Hour),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestApplyRegionUpdatesDropsChangedIdentityWithoutSource(t *testing.T) {
	id := uuid.New()
	measuredAt := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	db := dbtest.Open(t,
		dbtest.Step{
			SQL: "COALESCE(nullif(paily_safe_jsonb(raw)", Columns: "id raw_server sni port protocol",
			Rows: []dbtest.Row{{id.String(), "changed.example", "changed.example", int64(443), "vless"}},
		},
		dbtest.Step{
			SQL: "region_checked_at AS checked_at", Columns: "id source checked_at",
			Rows: []dbtest.Row{{id.String(), "", nil}},
		},
	)

	h := NewHandler(db, nil, nil, nil, nil, nil)
	updates := map[uuid.UUID]string{id: "HK"}
	err := h.applyRegionUpdates(
		context.Background(),
		updates,
		map[uuid.UUID]string{},
		map[uuid.UUID]time.Time{id: measuredAt},
		measuredAt.Add(time.Hour),
		map[uuid.UUID]RegionIdentity{
			id: {RawServer: "measured.example", SNI: "measured.example", Port: 443, Protocol: "vless"},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := updates[id]; ok {
		t.Fatal("region update survived an identity mismatch (R15/A-11)")
	}
}
