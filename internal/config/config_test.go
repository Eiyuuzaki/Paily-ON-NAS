package config

import (
	"strings"
	"testing"
)

// Load must surface PAILY_AUTH_SUBSCRIBE_TOKEN. Viper's AutomaticEnv only
// answers for keys it already knows, and the shipped examples never mention
// auth.subscribe_token, so without an explicit default the variable was
// silently ignored: the service then ran with an empty token and the
// subscription endpoint fell open. Guard the key's presence, not just the
// parse.
func TestDefaultsMatchProductionDeployment(t *testing.T) {
	t.Chdir(t.TempDir()) // never pick up a developer's real config.yaml
	t.Setenv("PAILY_AUTH_JWT_SECRET", strings.Repeat("k", 32))
	t.Setenv("PAILY_AUTH_SERVICE_SECRET", "svc-token-value-long")
	t.Setenv("PAILY_AUTH_ADMIN_PASSWORD", "admin-pass-value")
	t.Setenv("PAILY_DATABASE_DSN", "host=db.example dbname=example")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Port != 21380 {
		t.Fatalf("server.port = %d, want production default 21380", cfg.Server.Port)
	}
	if cfg.Database.Type != "postgres" {
		t.Fatalf("database.type = %q, want production default postgres", cfg.Database.Type)
	}
	if cfg.Database.DSN != "host=db.example dbname=example" {
		t.Fatalf("database.dsn = %q, want configured DSN from env", cfg.Database.DSN)
	}
}

func TestSubscribeTokenReadsFromEnv(t *testing.T) {
	t.Chdir(t.TempDir()) // never pick up a developer's real config.yaml
	t.Setenv("PAILY_AUTH_JWT_SECRET", strings.Repeat("k", 32))
	t.Setenv("PAILY_AUTH_SERVICE_SECRET", "svc-token-value-long")
	t.Setenv("PAILY_AUTH_ADMIN_PASSWORD", "admin-pass-value")
	t.Setenv("PAILY_AUTH_SUBSCRIBE_TOKEN", "sub-token-from-env")
	t.Setenv("PAILY_DATABASE_DSN", "host=db.example dbname=example")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Auth.SubscribeToken != "sub-token-from-env" {
		t.Fatalf("auth.subscribe_token not read from env, got %q", cfg.Auth.SubscribeToken)
	}
	if cfg.Database.DSN != "host=db.example dbname=example" {
		t.Fatalf("database.dsn = %q, want configured DSN from env", cfg.Database.DSN)
	}
}

func TestValidateTrustedProxiesRejectsInvalidCIDR(t *testing.T) {
	cfg := &Config{}
	cfg.Server.TrustedProxies = []string{"172.16.0.0/12", "192.0.2.0/33"}
	if err := cfg.normalizeTrustedProxies(); err == nil {
		t.Fatal("expected invalid trusted proxy CIDR to fail validation")
	}
}

func TestValidateTrustedProxiesAcceptsIPAndCIDR(t *testing.T) {
	cfg := &Config{}
	cfg.Server.TrustedProxies = []string{"172.16.0.0/12", "192.0.2.10", "2001:db8::1"}
	if err := cfg.normalizeTrustedProxies(); err != nil {
		t.Fatalf("valid trusted proxies returned error: %v", err)
	}
}

// Env lists are written "a, b": the space after the comma must not fail
// startup, and empties from a trailing comma are dropped, not trusted.
func TestNormalizeTrustedProxiesTrimsAndDropsEmpty(t *testing.T) {
	cfg := &Config{}
	cfg.Server.TrustedProxies = []string{" 172.20.0.250 ", " fd00:beef:10::250", ""}
	if err := cfg.normalizeTrustedProxies(); err != nil {
		t.Fatalf("spaced trusted proxies returned error: %v", err)
	}
	want := []string{"172.20.0.250", "fd00:beef:10::250"}
	if len(cfg.Server.TrustedProxies) != len(want) {
		t.Fatalf("trusted_proxies = %v, want %v", cfg.Server.TrustedProxies, want)
	}
	for i := range want {
		if cfg.Server.TrustedProxies[i] != want[i] {
			t.Fatalf("trusted_proxies = %v, want %v", cfg.Server.TrustedProxies, want)
		}
	}
}

// A /0 entry is allowed (deliberate trust-all) but must not be silent;
// the warning goes to stderr, so this only pins that it validates.
func TestNormalizeTrustedProxiesAllowsSlashZero(t *testing.T) {
	cfg := &Config{}
	cfg.Server.TrustedProxies = []string{"0.0.0.0/0", "::/0"}
	if err := cfg.normalizeTrustedProxies(); err != nil {
		t.Fatalf("/0 trusted proxies returned error: %v", err)
	}
}

// Fail-closed is the binary default, not only compose's env guard: a
// minimal env-only run with no subscribe token and no require-token key
// must refuse subscriptions (401), and opening them takes an explicit
// false.
func TestSubscribeRequireTokenDefaultsTrue(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  string // "" = unset
		want bool
	}{
		{"unset defaults to required", "", true},
		{"explicit false opens", "false", false},
		{"explicit true requires", "true", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("PAILY_AUTH_JWT_SECRET", strings.Repeat("k", 32))
			t.Setenv("PAILY_AUTH_SERVICE_SECRET", "svc-token-value-long")
			t.Setenv("PAILY_AUTH_ADMIN_PASSWORD", "admin-pass-value")
			t.Setenv("PAILY_DATABASE_DSN", "host=db.example dbname=example")
			if tc.env != "" {
				t.Setenv("PAILY_AUTH_SUBSCRIBE_REQUIRE_TOKEN", tc.env)
			}
			cfg, err := Load("")
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Auth.SubscribeRequireToken != tc.want {
				t.Fatalf("subscribe_require_token = %v, want %v", cfg.Auth.SubscribeRequireToken, tc.want)
			}
		})
	}
}

// The panel link port follows the injected host-side port and falls
// back to the listen port when unset (direct binary runs).
func TestEffectiveLanPort(t *testing.T) {
	if got := (ServerConfig{Port: 21380}).EffectiveLanPort(); got != 21380 {
		t.Fatalf("unset lan_port: got %d, want listen port 21380", got)
	}
	if got := (ServerConfig{Port: 21380, LanPort: 31380}).EffectiveLanPort(); got != 31380 {
		t.Fatalf("injected lan_port: got %d, want 31380", got)
	}
}
