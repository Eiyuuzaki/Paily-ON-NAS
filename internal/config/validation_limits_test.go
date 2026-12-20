package config

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestValidateCheckerCredentials(t *testing.T) {
	secret := strings.Repeat("c", 16)
	for _, tc := range []struct {
		name    string
		tag     string
		secret  string
		wantErr string
	}{
		{"valid minimum", "example", secret, ""},
		{"placeholder", "example", "CHANGE_ME_CHECKER_SECRET", "checkers[0].secret must not be a placeholder value"},
		{"empty secret", "example", "", "checkers[0].secret is required"},
		{"short secret", "example", strings.Repeat("c", 15), "checkers[0].secret must be at least 16 characters"},
		{"empty tag", "", secret, "checkers[0].tag is required"},
		{"whitespace-only tag", " \t\n", secret, "checkers[0].tag is required"},
		{"leading tag whitespace", " example", secret, "checkers[0].tag must not have leading or trailing whitespace"},
		{"trailing tag whitespace", "example\t", secret, "checkers[0].tag must not have leading or trailing whitespace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Checkers = []CheckerEntry{{Tag: tc.tag, Secret: tc.secret}}
			err := cfg.validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validate() = %v, want success", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validate() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateSecretMinimumLengths(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*AuthConfig)
		wantErr string
	}{
		{"service short", func(a *AuthConfig) { a.ServiceSecret = strings.Repeat("x", 1) }, "auth.service_secret must be at least 16 characters"},
		{"service below minimum", func(a *AuthConfig) { a.ServiceSecret = strings.Repeat("s", 15) }, "auth.service_secret must be at least 16 characters"},
		{"service minimum", func(a *AuthConfig) { a.ServiceSecret = strings.Repeat("s", 16) }, ""},
		{"admin short", func(a *AuthConfig) { a.AdminPassword = strings.Repeat("x", 1) }, "must be at least 8 characters"},
		{"admin below minimum", func(a *AuthConfig) { a.AdminPassword = strings.Repeat("a", 7) }, "must be at least 8 characters"},
		{"admin minimum", func(a *AuthConfig) { a.AdminPassword = strings.Repeat("a", 8) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mutate(&cfg.Auth)
			err := cfg.validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validate() = %v, want success", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validate() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateSubscribeToken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		token   string
		wantErr string
	}{
		{"empty", "", ""},
		{"short", "1", "auth.subscribe_token must be at least 16 characters"},
		{"below minimum", strings.Repeat("t", 15), "auth.subscribe_token must be at least 16 characters"},
		{"minimum", strings.Repeat("t", 16), ""},
		{"placeholder", "CHANGE_ME_SUBSCRIBE_TOKEN", "auth.subscribe_token must not be a placeholder value"},
		{"blacklisted", "secret", "auth.subscribe_token must not be a placeholder value"},
		{"leading whitespace", " " + strings.Repeat("t", 16), "auth.subscribe_token must not have leading or trailing whitespace"},
		{"trailing whitespace", strings.Repeat("t", 16) + "\t", "auth.subscribe_token must not have leading or trailing whitespace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Auth.SubscribeToken = tc.token
			err := cfg.validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validate() = %v, want success", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validate() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateServerPort(t *testing.T) {
	for _, tc := range []struct {
		name    string
		port    int
		wantErr bool
	}{
		{"negative", -1, true},
		{"zero", 0, true},
		{"too large", 65536, true},
		{"minimum", 1, false},
		{"maximum", 65535, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Server.Port = tc.port
			err := cfg.validate()
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "server.port must be between 1 and 65535") {
					t.Fatalf("validate() = %v, want port range error", err)
				}
			} else if err != nil {
				t.Fatalf("validate() = %v, want success", err)
			}
		})
	}
}

func TestValidateDatabaseDSN(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dbType  string
		dsn     string
		wantErr bool
	}{
		{"postgres empty", "postgres", "", true},
		{"postgres whitespace-only", "postgres", " \t\n", true},
		{"sqlite empty", "sqlite", "", true},
		{"sqlite whitespace-only", "sqlite", " \t\n", true},
		{"postgres surrounding spaces", "postgres", " host=db.example dbname=example ", false},
		{"sqlite surrounding spaces", "sqlite", " example.db ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Database.Type = tc.dbType
			cfg.Database.DSN = tc.dsn
			err := cfg.validate()
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "database.dsn is required") {
					t.Fatalf("validate() = %v, want required DSN error", err)
				}
			} else if err != nil {
				t.Fatalf("validate() = %v, want success", err)
			}
			if cfg.Database.DSN != tc.dsn {
				t.Fatalf("validate() changed database.dsn to %q, want %q", cfg.Database.DSN, tc.dsn)
			}
		})
	}
}

func TestLoadEmptyCheckersEnvironment(t *testing.T) {
	t.Chdir(t.TempDir())
	auth := validAuth()
	t.Setenv("PAILY_AUTH_JWT_SECRET", auth.JWTSecret)
	t.Setenv("PAILY_AUTH_SERVICE_SECRET", auth.ServiceSecret)
	t.Setenv("PAILY_AUTH_ADMIN_PASSWORD", auth.AdminPassword)
	t.Setenv("PAILY_DATABASE_DSN", "host=db.example dbname=example")
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"whitespace-only", "   "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PAILY_CHECKERS", tc.raw)
			cfg, err := Load("")
			if err != nil {
				t.Fatalf("Load() with PAILY_CHECKERS=%q: %v", tc.raw, err)
			}
			if len(cfg.Checkers) != 0 {
				t.Fatalf("Load() returned %d checkers, want 0", len(cfg.Checkers))
			}
		})
	}
}

func TestValidateBcryptCostFloor(t *testing.T) {
	hashAtCost := func(cost int) string {
		t.Helper()
		hash, err := bcrypt.GenerateFromPassword([]byte("correct horse battery staple"), cost)
		if err != nil {
			t.Fatalf("GenerateFromPassword(cost %d) = %v", cost, err)
		}
		return string(hash)
	}

	cost4Hash := hashAtCost(4)
	cost9Hash := hashAtCost(9)
	cost10Hash := hashAtCost(10)

	for _, tc := range []struct {
		name    string
		mutate  func(*AuthConfig)
		wantErr string
	}{
		{"cost 4", func(a *AuthConfig) { a.AdminPassword = cost4Hash }, "bcrypt cost 4 is below the minimum 10"},
		{"cost 9", func(a *AuthConfig) { a.AdminPassword = cost9Hash }, "bcrypt cost 9 is below the minimum 10"},
		{"cost 10", func(a *AuthConfig) { a.AdminPassword = cost10Hash }, ""},
		{"malformed bcrypt hash", func(a *AuthConfig) { a.AdminPassword = fmt.Sprintf("$2a$10$%s", "tooshort") }, "malformed bcrypt hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mutate(&cfg.Auth)
			err := cfg.validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validate() = %v, want success", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validate() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}
