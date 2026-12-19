package db

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// Verify 8-4: an empty format name must not reach the database at all —
// the old struct condition dropped the filter and First read another
// format's row.
func TestSeedFormatConfigRejectsEmptyName(t *testing.T) {
	db := dbtest.Open(t) // no steps: any query fails the test
	SeedFormatConfig(db, "", []byte(`{"template":"example"}`))
}

// Verify 8-7: an absurd ConnMaxLifetimeMinutes must clamp instead of
// overflowing time.Duration.
func TestConnectionPoolSettingsClampsLifetime(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Type = "postgres"
	cfg.Database.ConnMaxLifetimeMinutes = 1 << 60
	_, _, lifetime := connectionPoolSettings(cfg)
	want := time.Duration(60*24*365*10) * time.Minute
	if lifetime != want {
		t.Fatalf("lifetime = %v, want clamped %v", lifetime, want)
	}
	cfg.Database.ConnMaxLifetimeMinutes = 45
	_, _, lifetime = connectionPoolSettings(cfg)
	if lifetime != 45*time.Minute {
		t.Fatalf("lifetime = %v, want 45m", lifetime)
	}
}
