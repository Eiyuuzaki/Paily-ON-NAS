package config

import (
	"os"
	"strings"
	"testing"
)

func setConfigSearchEnv(t *testing.T) {
	t.Helper()
	t.Setenv("PAILY_AUTH_JWT_SECRET", strings.Repeat("k", 32))
	t.Setenv("PAILY_AUTH_SERVICE_SECRET", "svc-token-value-long")
	t.Setenv("PAILY_AUTH_ADMIN_PASSWORD", "admin-pass-value")
	t.Setenv("PAILY_DATABASE_DSN", "host=db.example dbname=example")
}

func writeConfigFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadPrefersYAMLOverJSON(t *testing.T) {
	t.Chdir(t.TempDir())
	setConfigSearchEnv(t)
	writeConfigFile(t, "config.json", `{"server":{"port":1111}}`)
	writeConfigFile(t, "config.yaml", "server:\n  port: 2222\n")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Port != 2222 {
		t.Fatalf("server.port = %d, want 2222 from config.yaml", cfg.Server.Port)
	}
}

func TestLoadIgnoresJSONOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	setConfigSearchEnv(t)
	writeConfigFile(t, "config.json", `{"server":{"port":1111}}`)
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Port != 21380 {
		t.Fatalf("server.port = %d, want default 21380 (config.json ignored)", cfg.Server.Port)
	}
}

func TestLoadFindsConfigYML(t *testing.T) {
	t.Chdir(t.TempDir())
	setConfigSearchEnv(t)
	writeConfigFile(t, "config.yml", "server:\n  port: 3333\n")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Port != 3333 {
		t.Fatalf("server.port = %d, want 3333 from config.yml", cfg.Server.Port)
	}
}
