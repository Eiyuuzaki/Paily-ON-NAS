package config

import (
	"crypto/rand"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// Audit 9-7: with no config file at all, every env-only leaf key must land
// in the loaded config (AutomaticEnv only answers for keys viper knows).
func TestLoadEnvironmentOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	admin, service, subscription, checker := rand.Text(), rand.Text(), rand.Text(), rand.Text()
	signing := rand.Text() + rand.Text()

	t.Setenv("PAILY_SERVER_PORT", "23456")
	t.Setenv("PAILY_SERVER_LAN_PORT", "23457")
	t.Setenv("PAILY_SERVER_LAN_BIND", "")
	t.Setenv("PAILY_SERVER_LAN_VIA_UI", "")
	t.Setenv("PAILY_SERVER_CORS_ORIGINS", "https://panel.example,https://status.example")
	t.Setenv("PAILY_SERVER_TRUSTED_PROXIES", "127.0.0.1,192.0.2.0/24")
	t.Setenv("PAILY_SERVER_VERBOSE", "true")
	t.Setenv("PAILY_DATABASE_TYPE", "postgres")
	t.Setenv("PAILY_DATABASE_DSN", "host=db.example dbname=example")
	t.Setenv("PAILY_DATABASE_MAX_OPEN_CONNS", "12")
	t.Setenv("PAILY_DATABASE_MAX_IDLE_CONNS", "3")
	t.Setenv("PAILY_DATABASE_CONN_MAX_LIFETIME_MINUTES", "7")
	t.Setenv("PAILY_AUTH_ADMIN_PASSWORD", admin)
	t.Setenv("PAILY_AUTH_SERVICE_SECRET", service)
	t.Setenv("PAILY_AUTH_JWT_SECRET", signing)
	t.Setenv("PAILY_AUTH_SUBSCRIBE_TOKEN", subscription)
	t.Setenv("PAILY_AUTH_SUBSCRIBE_REQUIRE_TOKEN", "true")
	checkers, err := json.Marshal([]CheckerEntry{{Tag: "example", Secret: checker, DefaultPreset: "all"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAILY_CHECKERS", string(checkers))
	t.Setenv("PAILY_DEFAULT_PRESET", "all")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{
		Server: ServerConfig{
			Port:           23456,
			LanPort:        23457,
			CORSOrigins:    []string{"https://panel.example", "https://status.example"},
			TrustedProxies: []string{"127.0.0.1", "192.0.2.0/24"},
			Verbose:        true,
		},
		Database: DatabaseConfig{
			Type:                   "postgres",
			DSN:                    "host=db.example dbname=example",
			MaxOpenConns:           12,
			MaxIdleConns:           3,
			ConnMaxLifetimeMinutes: 7,
		},
		Auth: AuthConfig{
			AdminPassword:         admin,
			ServiceSecret:         service,
			JWTSecret:             signing,
			SubscribeToken:        subscription,
			SubscribeRequireToken: true,
		},
		Checkers: []CheckerEntry{{
			Tag:           "example",
			Secret:        checker,
			DefaultPreset: "all",
		}},
		DefaultPreset: "all",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatal("environment configuration differs from expected values")
	}
	for _, tc := range []struct {
		bind, override string
		viaUI          bool
	}{
		{"127.0.0.1", "", true},
		{"[::1]", "", true},
		{"192.0.2.20", "", false},
		{"localhost", "", true},
		{"LOCALHOST.", "", true},
		{"0.0.0.0", "", false},
		{"[::]", "", false},
		{"[::1]", "false", false},
		{"", "true", true},
	} {
		t.Setenv("PAILY_SERVER_LAN_BIND", tc.bind)
		t.Setenv("PAILY_SERVER_LAN_VIA_UI", tc.override)
		got, err := Load("")
		wantBind := strings.Trim(tc.bind, "[]")
		if err != nil || got.Server.LanViaUI != tc.viaUI || got.Server.LanBind != wantBind || got.Server.EffectiveLanPort() != 23457 {
			t.Fatalf("LAN link mode for %q override %q, want proxy=%v, err=%v", tc.bind, tc.override, tc.viaUI, err)
		}
	}
}

// Audits 9-8/9-9: whitespace-padded secrets and malformed bcrypt hashes are
// refused at startup with the field named.
func TestValidateSecrets(t *testing.T) {
	admin, service, checker := rand.Text(), rand.Text(), rand.Text()
	signing := rand.Text() + rand.Text()
	base := Config{
		Server: ServerConfig{
			Port: 21380,
		},
		Database: DatabaseConfig{
			Type: "postgres",
			DSN:  "host=db.example dbname=example",
		},
		Auth: AuthConfig{
			AdminPassword: admin,
			ServiceSecret: service,
			JWTSecret:     signing,
		},
		Checkers: []CheckerEntry{{Tag: "example", Secret: checker}},
	}
	for _, tc := range []struct {
		name    string
		service string
		checker string
		field   string
	}{
		{"service leading", " " + service, checker, "auth.service_secret"},
		{"service trailing", service + "\t", checker, "auth.service_secret"},
		{"checker leading", service, "\t" + checker, "checkers[0].secret"},
		{"checker trailing", service, checker + " ", "checkers[0].secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			cfg.Auth.ServiceSecret = tc.service
			cfg.Checkers = []CheckerEntry{{Tag: "example", Secret: tc.checker}}
			if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), tc.field+" must not have leading or trailing whitespace") {
				t.Fatalf("validate() = %v", err)
			}
		})
	}
	for _, prefix := range []string{"$2a$", "$2b$", "$2y$"} {
		t.Run("malformed "+prefix, func(t *testing.T) {
			cfg := base
			candidate := prefix + "broken"
			cfg.Auth.AdminPassword = candidate
			if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), "auth.admin_password is a malformed bcrypt hash") {
				t.Fatalf("validate() = %v", err)
			}
		})
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(base.Auth.AdminPassword), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"$2a$", "$2b$", "$2y$"} {
		cfg := base
		candidate := prefix + string(hash)[4:]
		cfg.Auth.AdminPassword = candidate
		if err := cfg.validate(); err != nil {
			t.Fatalf("valid %s hash rejected: %v", prefix, err)
		}
	}
}
