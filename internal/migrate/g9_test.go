package migrate

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestSourceConflicts(t *testing.T) {
	base := model.Source{ID: uuid.New(), Type: "subscribe", Content: "https://example.invalid/a", Status: "active"}
	cases := []struct {
		name     string
		edit     func(*model.Source)
		conflict bool
	}{
		{"identical", func(s *model.Source) {}, false},
		{"content", func(s *model.Source) { s.Content = "https://example.invalid/b" }, true},
		{"usage", func(s *model.Source) { s.Upload, s.Download, s.Total, s.Expire = 1, 2, 3, 4 }, false},
		{"timestamps", func(s *model.Source) { s.CreatedAt, s.UpdatedAt = time.Now(), time.Now() }, false},
		{"derived hash", func(s *model.Source) { s.ContentHash = "stale" }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := base
			tc.edit(&row)
			got := sourceConflicts([]model.Source{row}, []model.Source{base})
			if tc.conflict {
				if !slices.Equal(got, []string{base.ID.String()}) {
					t.Fatalf("conflicts = %v, want [%s]", got, base.ID)
				}
			} else if len(got) != 0 {
				t.Fatalf("unexpected conflicts: %v", got)
			}
		})
	}
	cross := base
	cross.ID = uuid.New()
	if conflicts, skipped := compareSources([]model.Source{cross}, []model.Source{base}); len(conflicts) != 0 || !slices.Equal(skipped, []string{cross.ID.String()}) {
		t.Fatalf("equivalent cross-ID: conflicts=%v skipped=%v", conflicts, skipped)
	}
	if conflicts, skipped := compareSources([]model.Source{base}, []model.Source{base, cross}); !slices.Equal(conflicts, []string{base.ID.String()}) || len(skipped) != 0 {
		t.Fatalf("ambiguous identity: conflicts=%v skipped=%v", conflicts, skipped)
	}
	cross.Type = "node"
	if got := sourceConflicts([]model.Source{cross}, []model.Source{base}); len(got) != 0 {
		t.Fatalf("different types must not share an identity: %v", got)
	}
}

func TestSponsorConflicts(t *testing.T) {
	base := model.Sponsor{ID: uuid.New(), Name: "example", Text: "old", FilterExpr: "true", Priority: 1}
	changed := base
	changed.Text = "new"
	if got := sponsorConflicts([]model.Sponsor{changed}, []model.Sponsor{base}); !slices.Equal(got, []string{base.ID.String()}) {
		t.Fatalf("conflicts = %v, want [%s]", got, base.ID)
	}
	same := base
	same.UpdatedAt = time.Now()
	if got := sponsorConflicts([]model.Sponsor{base}, []model.Sponsor{same}); len(got) != 0 {
		t.Fatalf("timestamp-only conflicts: %v", got)
	}
}

func TestCFAccountConflicts(t *testing.T) {
	base := model.CFAccount{ID: uuid.New(), Name: "example", Enabled: true}
	changed := base
	changed.Enabled = !base.Enabled
	if got := cfAccountConflicts([]model.CFAccount{changed}, []model.CFAccount{base}); !slices.Equal(got, []string{base.ID.String()}) {
		t.Fatalf("conflicts = %v, want [%s]", got, base.ID)
	}
	same := base
	now := time.Now()
	same.Health, same.LastCheckAt = "down", &now
	same.CreatedAt, same.UpdatedAt = now, now
	if got := cfAccountConflicts([]model.CFAccount{base}, []model.CFAccount{same}); len(got) != 0 {
		t.Fatalf("runtime-only conflicts: %v", got)
	}
}

func TestSkippedIdentical(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	sourceSame := model.Source{ID: a, Type: "node", Content: "same"}
	sourceChanged := model.Source{ID: b, Type: "node", Content: "new"}
	sourceOld := sourceChanged
	sourceOld.Content = "old"
	conflicts, skipped := compareSources([]model.Source{sourceChanged, sourceSame}, []model.Source{sourceSame, sourceOld})
	assert := func(table string, conflicts, skipped []string) {
		t.Helper()
		if !slices.Equal(conflicts, []string{b.String()}) {
			t.Fatalf("%s conflicts = %v, want [%s]", table, conflicts, b)
		}
		if !slices.Equal(skipped, []string{a.String()}) {
			t.Fatalf("%s skipped = %v, want [%s]", table, skipped, a)
		}
	}
	assert("sources", conflicts, skipped)
	sponsorSame := model.Sponsor{ID: a, Name: "same"}
	sponsorChanged := model.Sponsor{ID: b, Name: "new"}
	sponsorOld := sponsorChanged
	sponsorOld.Name = "old"
	conflicts, skipped = compareSponsors([]model.Sponsor{sponsorChanged, sponsorSame}, []model.Sponsor{sponsorSame, sponsorOld})
	assert("sponsors", conflicts, skipped)
	accountSame := model.CFAccount{ID: a, Name: "same"}
	accountChanged := model.CFAccount{ID: b, Name: "new"}
	accountOld := accountChanged
	accountOld.Name = "old"
	conflicts, skipped = compareCFAccounts([]model.CFAccount{accountChanged, accountSame}, []model.CFAccount{accountSame, accountOld})
	assert("cf_accounts", conflicts, skipped)
}

// Cross-ID equivalent sponsor/account rows skip instead of duplicating
// into a non-empty target; a differing same-ID row still conflicts even
// when an equivalent cross-ID row exists.
func TestCrossIDEquivalentSponsorAndAccountSkipped(t *testing.T) {
	sponsor := model.Sponsor{ID: uuid.New(), Name: "example", Text: "t", FilterExpr: "true", Priority: 1}
	sponsorCross := sponsor
	sponsorCross.ID = uuid.New()
	if conflicts, skipped := compareSponsors([]model.Sponsor{sponsorCross}, []model.Sponsor{sponsor}); len(conflicts) != 0 || !slices.Equal(skipped, []string{sponsorCross.ID.String()}) {
		t.Fatalf("sponsor cross-ID equivalent: conflicts=%v skipped=%v", conflicts, skipped)
	}
	sponsorChanged := sponsor
	sponsorChanged.Text = "other"
	if conflicts, skipped := compareSponsors([]model.Sponsor{sponsorChanged}, []model.Sponsor{sponsor, sponsorCross}); !slices.Equal(conflicts, []string{sponsor.ID.String()}) || len(skipped) != 0 {
		t.Fatalf("sponsor same-ID differing: conflicts=%v skipped=%v", conflicts, skipped)
	}
	account := model.CFAccount{ID: uuid.New(), Name: "example", Role: "backup", Enabled: true}
	accountCross := account
	accountCross.ID = uuid.New()
	if conflicts, skipped := compareCFAccounts([]model.CFAccount{accountCross}, []model.CFAccount{account}); len(conflicts) != 0 || !slices.Equal(skipped, []string{accountCross.ID.String()}) {
		t.Fatalf("account cross-ID equivalent: conflicts=%v skipped=%v", conflicts, skipped)
	}
	accountChanged := account
	accountChanged.Enabled = false
	if conflicts, skipped := compareCFAccounts([]model.CFAccount{accountChanged}, []model.CFAccount{account, accountCross}); !slices.Equal(conflicts, []string{account.ID.String()}) || len(skipped) != 0 {
		t.Fatalf("account same-ID differing: conflicts=%v skipped=%v", conflicts, skipped)
	}
}

func TestMigrateTables(t *testing.T) {
	want := []string{"sources", "configs", "sponsors", "format_configs", "cf_accounts"}
	if !slices.Equal(migrateTables, want) {
		t.Fatalf("migrated tables = %v, want %v", migrateTables, want)
	}
}

func TestReadOptionalRowsMissingCFAccounts(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "legacy.sqlite")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	var rows []model.CFAccount
	if err := readOptionalRows(db, "cf_accounts", &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("absent optional table returned rows: %+v", rows)
	}
}
