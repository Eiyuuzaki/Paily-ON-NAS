package cfquota

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A reading only describes the UTC day it was taken in: Workers quota resets at
// that boundary, so an over-quota figure from yesterday must not keep a fleet
// filtered today. FetchedAt was written but never read until 2026-11-23.
func TestParseFetchedAt(t *testing.T) {
	cases := []struct {
		name string
		in   string
		ok   bool
	}{
		{"empty", "", false},
		{"garbage", "not-a-time", false},
		{"rfc3339", "2026-11-23T10:00:00Z", true},
		{"rfc3339 nano with offset", "2026-11-23T18:36:41.123456789+08:00", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, ok := parseFetchedAt(c.in); ok != c.ok {
				t.Fatalf("parseFetchedAt(%q) ok = %v, want %v", c.in, ok, c.ok)
			}
		})
	}
}

func TestUTCDayStart(t *testing.T) {
	// 2026-11-23 18:36 Beijing is still 2026-11-23 in UTC (10:36), so the day
	// boundary is the same; but 04:00 Beijing is the previous UTC day.
	bj := time.FixedZone("CST", 8*3600)
	cases := []struct {
		name string
		in   time.Time
		want string
	}{
		{"evening beijing same utc day", time.Date(2026, 11, 23, 18, 36, 0, 0, bj), "2026-11-23"},
		{"early morning beijing is previous utc day", time.Date(2026, 11, 23, 4, 0, 0, 0, bj), "2026-11-22"},
		{"just before utc midnight", time.Date(2026, 11, 23, 23, 59, 0, 0, time.UTC), "2026-11-23"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := utcDayStart(c.in).Format("2006-01-02")
			if got != c.want {
				t.Fatalf("utcDayStart(%v) = %s, want %s", c.in, got, c.want)
			}
			if utcDayStart(c.in).Location() != time.UTC {
				t.Fatal("day start must be expressed in UTC")
			}
		})
	}
}

// The boundary itself must count as the new day, not the old one:
// exercise the actual cache read across UTC midnight.
func TestStaleReadingIsDroppedAtBoundary(t *testing.T) {
	db := openAccountTagQuotaTestDB(t)
	id := uuid.New()
	if err := db.Exec(`INSERT INTO cf_accounts (id, name, account_tag, enabled) VALUES (?, ?, ?, ?)`,
		id.String(), "example account", "bound-tag", true).Error; err != nil {
		t.Fatal(err)
	}
	write := func(fetched time.Time) {
		body, err := json.Marshal(map[string]any{
			"fetched_at": fetched.Format(time.RFC3339Nano),
			"usage_date": fetched.UTC().Format("2006-01-02"),
			"payload":    map[string]any{"total_today": 100, "quota_daily": 100, "account_tag": "bound-tag"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`INSERT INTO configs (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, CacheKey(id), string(body)).Error; err != nil {
			t.Fatal(err)
		}
	}
	dayStart := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	// Yesterday 23:59:59 reading, read at today's boundary: stale.
	write(dayStart.Add(-time.Second))
	got, err := exhaustedAt(db, dayStart)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[id]; ok {
		t.Fatal("yesterday's exhausted reading must not filter today")
	}
	// Reading taken exactly at the boundary counts as today.
	write(dayStart)
	got, err = exhaustedAt(db, dayStart)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[id]; !ok {
		t.Fatal("boundary reading must count as today and filter")
	}
}
