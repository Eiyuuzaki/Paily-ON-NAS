package config

import (
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// Audit 9-7: with no config file at all, every env-only leaf key must land
// in the loaded config (AutomaticEnv only answers for keys viper knows).
func TestLoadEnvironmentOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PAILY_SERVER_PORT", "23456")
	t.Setenv("PAILY_SERVER_LAN_PORT", "23457")
	t.Setenv("PAILY_SERVER_CORS_ORIGINS", "https://panel.example,https://status.example")
	t.Setenv("PAILY_SERVER_TRUSTED_PROXIES", "127.0.0.1,192.0.2.0/24")
	t.Setenv("PAILY_SERVER_VERBOSE", "true")
	t.Setenv("PAILY_DATABASE_TYPE", "postgres")
	t.Setenv("PAILY_DATABASE_DSN", "host=db.example dbname=example")
	t.Setenv("PAILY_DATABASE_MAX_OPEN_CONNS", "12")
	t.Setenv("PAILY_DATABASE_MAX_IDLE_CONNS", "3")
	t.Setenv("PAILY_DATABASE_CONN_MAX_LIFETIME_MINUTES", "7")
	t.Setenv("PAILY_AUTH_ADMIN_PASSWORD", "example-admin-value")
	t.Setenv("PAILY_AUTH_SERVICE_SECRET", "example-service-value")
	t.Setenv("PAILY_AUTH_JWT_SECRET", "example-jwt-key-0123456789abcdef0123456789")
	t.Setenv("PAILY_AUTH_SUBSCRIBE_TOKEN", "example-subscribe-value")
	t.Setenv("PAILY_AUTH_SUBSCRIBE_REQUIRE_TOKEN", "true")
	t.Setenv("PAILY_CHECKERS", `[{"tag":"example","secret":"example-checker-value","default_preset":"all"}]`)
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
			AdminPassword:         "example-admin-value",
			ServiceSecret:         "example-service-value",
			JWTSecret:             "example-jwt-key-0123456789abcdef0123456789",
			SubscribeToken:        "example-subscribe-value",
			SubscribeRequireToken: true,
		},
		Checkers: []CheckerEntry{{
			Tag:           "example",
			Secret:        "example-checker-value",
			DefaultPreset: "all",
		}},
		DefaultPreset: "all",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Load() = %#v, want %#v", cfg, want)
	}
}

// Audits 9-8/9-9: whitespace-padded secrets and malformed bcrypt hashes are
// refused at startup with the field named.
func TestValidateSecrets(t *testing.T) {
	base := Config{
		Server: ServerConfig{
			Port: 21380,
		},
		Database: DatabaseConfig{
			Type: "postgres",
			DSN:  "host=db.example dbname=example",
		},
		Auth: AuthConfig{
			AdminPassword: "example-admin-value",
			ServiceSecret: "example-service-value",
			JWTSecret:     "example-jwt-key-0123456789abcdef0123456789",
		},
		Checkers: []CheckerEntry{{Tag: "example", Secret: "example-checker-value"}},
	}
	for _, tc := range []struct {
		name    string
		service string
		checker string
		field   string
	}{
		{"service leading", " example-service-value", "example-checker-value", "auth.service_secret"},
		{"service trailing", "example-service-value\t", "example-checker-value", "auth.service_secret"},
		{"checker leading", "example-service-value", "\texample-checker-value", "checkers[0].secret"},
		{"checker trailing", "example-service-value", "example-checker-value ", "checkers[0].secret"},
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
			cfg.Auth.AdminPassword = prefix + "broken"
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
		cfg.Auth.AdminPassword = prefix + string(hash)[4:]
		if err := cfg.validate(); err != nil {
			t.Fatalf("valid %s hash rejected: %v", prefix, err)
		}
	}
}
