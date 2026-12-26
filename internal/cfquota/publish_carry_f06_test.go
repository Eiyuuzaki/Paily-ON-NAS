package cfquota

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Audit F06: a missing usage reading after a failed refresh must not
// publish as a quota recovery; a valid zero, a binding switch, and the
// UTC day boundary still release.

func publishCarry(t *testing.T, db *gorm.DB) PublishResult {
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	result, err := PublishExhausted(tx)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	return result
}

func carryUsage(t *testing.T, db *gorm.DB, id uuid.UUID, total int) {
	now := time.Now().UTC()
	f := now
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 1, 0, 0, 0, time.UTC)
	if cutoff.Before(f) {
		f = cutoff
	}
	insertRetestConfig(t, db, CacheKey(id), fmt.Sprintf(`{"fetched_at":%q,"usage_date":%q,"payload":{"total_today":%d,"quota_daily":100,"account_tag":%q}}`, f.Format(time.RFC3339), now.Format("2006-01-02"), total, "tag-"+id.String()))
}

func carryState(day string, ids ...uuid.UUID) string {
	s := "{"
	for i, id := range ids {
		if i > 0 {
			s += ","
		}
		s += fmt.Sprintf("%q:{\"day\":%q,\"tag\":%q,\"exhausted\":true}", id.String(), day, "tag-"+id.String())
	}
	return s + "}"
}

func TestPublishCarryF06(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	cases := []struct {
		name  string
		setup func(*testing.T, *gorm.DB, uuid.UUID)
		check func(*testing.T, *gorm.DB, uuid.UUID, PublishResult)
	}{
		{
			name: "missing-carries",
			setup: func(t *testing.T, db *gorm.DB, x uuid.UUID) {
				insertRetestConfig(t, db, IDsKey, x.String())
				insertRetestConfig(t, db, DayKey, today)
				insertRetestConfig(t, db, StateKey, carryState(today, x))
			},
			check: func(t *testing.T, db *gorm.DB, x uuid.UUID, got PublishResult) {
				if len(got.Released) != 0 || len(got.Added) != 0 {
					t.Fatalf("Released/Added: got %v/%v, want []/[]", got.Released, got.Added)
				}
				if v := readConfig(t, db, IDsKey); v != x.String() {
					t.Fatalf("IDsKey: got %q, want %q", v, x.String())
				}
				if v := readConfig(t, db, RetestKey); v != "" {
					t.Fatalf("RetestKey: got %q, want %q", v, "")
				}
			},
		},
		{
			name: "missing-no-state",
			setup: func(t *testing.T, db *gorm.DB, x uuid.UUID) {
				insertRetestConfig(t, db, IDsKey, x.String())
				insertRetestConfig(t, db, DayKey, today)
			},
			check: func(t *testing.T, db *gorm.DB, x uuid.UUID, got PublishResult) {
				if len(got.Released) != 0 {
					t.Fatalf("Released: got %v, want []", got.Released)
				}
				if again := publishCarry(t, db); len(again.Released) != 0 {
					t.Fatalf("second Released: got %v, want []", again.Released)
				}
				if v := readConfig(t, db, IDsKey); v != x.String() {
					t.Fatalf("IDsKey: got %q, want %q", v, x.String())
				}
			},
		},
		{
			name: "true-zero",
			setup: func(t *testing.T, db *gorm.DB, x uuid.UUID) {
				insertRetestConfig(t, db, IDsKey, x.String())
				insertRetestConfig(t, db, DayKey, today)
				insertRetestConfig(t, db, StateKey, carryState(today, x))
				carryUsage(t, db, x, 0)
			},
			check: func(t *testing.T, db *gorm.DB, x uuid.UUID, got PublishResult) {
				if len(got.Released) != 1 || got.Released[0] != x {
					t.Fatalf("Released: got %v, want [%s]", got.Released, x)
				}
				if v := readConfig(t, db, IDsKey); v != "" {
					t.Fatalf("IDsKey: got %q, want %q", v, "")
				}
				if v := readConfig(t, db, RetestKey); v != x.String() {
					t.Fatalf("RetestKey: got %q, want %q", v, x.String())
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newRetestSQLite(t)
			x := uuid.New()
			insertRetestAccount(t, db, x)
			tc.setup(t, db, x)
			tc.check(t, db, x, publishCarry(t, db))
		})
	}
}

func TestPublishCarryMoreF06(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")

	t.Run("binding-switch", func(t *testing.T) {
		db := newRetestSQLite(t)
		x := uuid.New()
		insertRetestAccount(t, db, x)
		insertRetestConfig(t, db, IDsKey, x.String())
		insertRetestConfig(t, db, DayKey, today)
		insertRetestConfig(t, db, StateKey, carryState(today, x))
		if err := db.Exec("UPDATE cf_accounts SET account_tag='tag-other' WHERE id=?", x.String()).Error; err != nil {
			t.Fatal(err)
		}
		got := publishCarry(t, db)
		if len(got.Released) != 1 || got.Released[0] != x {
			t.Fatalf("Released: got %v, want [%s]", got.Released, x)
		}
		if v := readConfig(t, db, IDsKey); v != "" {
			t.Fatalf("IDsKey: got %q, want %q", v, "")
		}
	})

	t.Run("cross-day", func(t *testing.T) {
		db := newRetestSQLite(t)
		x := uuid.New()
		insertRetestAccount(t, db, x)
		insertRetestConfig(t, db, IDsKey, x.String())
		insertRetestConfig(t, db, DayKey, yesterday)
		insertRetestConfig(t, db, StateKey, carryState(yesterday, x))
		got := publishCarry(t, db)
		if len(got.Released) != 1 || got.Released[0] != x {
			t.Fatalf("Released: got %v, want [%s]", got.Released, x)
		}
		if v := readConfig(t, db, IDsKey); v != "" {
			t.Fatalf("IDsKey: got %q, want %q", v, "")
		}
		if v := readConfig(t, db, RetestKey); v != x.String() {
			t.Fatalf("RetestKey: got %q, want %q", v, x.String())
		}
	})

	t.Run("others-publish", func(t *testing.T) {
		db := newRetestSQLite(t)
		x, y, z := uuid.New(), uuid.New(), uuid.New()
		insertRetestAccount(t, db, x)
		insertRetestAccount(t, db, y)
		insertRetestAccount(t, db, z)
		insertRetestConfig(t, db, IDsKey, x.String()+","+z.String())
		insertRetestConfig(t, db, DayKey, today)
		insertRetestConfig(t, db, StateKey, carryState(today, x, z))
		carryUsage(t, db, y, 100)
		carryUsage(t, db, z, 0)
		got := publishCarry(t, db)
		if len(got.Released) != 1 || got.Released[0] != z {
			t.Fatalf("Released: got %v, want [%s]", got.Released, z)
		}
		if len(got.Added) != 1 || got.Added[0] != y {
			t.Fatalf("Added: got %v, want [%s]", got.Added, y)
		}
		want := formatIDs(map[uuid.UUID]struct{}{x: {}, y: {}})
		if v := readConfig(t, db, IDsKey); v != want {
			t.Fatalf("IDsKey: got %q, want %q", v, want)
		}
		if v := readConfig(t, db, RetestKey); v != z.String() {
			t.Fatalf("RetestKey: got %q, want %q", v, z.String())
		}
	})
}
