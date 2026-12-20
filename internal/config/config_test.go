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
	err := validateTrustedProxies([]string{"172.16.0.0/12", "192.0.2.0/33"})
	if err == nil {
		t.Fatal("expected invalid trusted proxy CIDR to fail validation")
	}
}

func TestValidateTrustedProxiesAcceptsIPAndCIDR(t *testing.T) {
	if err := validateTrustedProxies([]string{"172.16.0.0/12", "192.0.2.10", "2001:db8::1"}); err != nil {
		t.Fatalf("valid trusted proxies returned error: %v", err)
	}
}
