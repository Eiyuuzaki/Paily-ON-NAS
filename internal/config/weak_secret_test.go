package config

import (
	"strings"
	"testing"
)

// validAuth is a base configuration whose secrets are not placeholders.
func validAuth() AuthConfig {
	return AuthConfig{
		JWTSecret:     strings.Repeat("k", 32),
		ServiceSecret: strings.Repeat("s", 20),
		AdminPassword: strings.Repeat("a", 20),
	}
}

// validConfig is a base configuration that passes startup validation.
func validConfig() Config {
	return Config{
		Server:   ServerConfig{Port: 21380},
		Database: DatabaseConfig{Type: "postgres", DSN: "host=db.example dbname=example"},
		Auth:     validAuth(),
	}
}

// The shipped .env.example spells placeholders with underscores
// (CHANGE_ME_admin_password) while the blacklist used hyphens, so a plain
// lowercased compare never matched and the example values started a server
// whose admin password was public. Comparison now folds '_' and whitespace.
func TestValidateRejectsUnderscorePlaceholders(t *testing.T) {
	cases := map[string]struct {
		mutate func(*AuthConfig)
	}{
		"admin placeholder":   {func(a *AuthConfig) { a.AdminPassword = "CHANGE_ME_admin_password" }},
		"service placeholder": {func(a *AuthConfig) { a.ServiceSecret = "CHANGE_ME_service_secret" }},
		"mixed case":          {func(a *AuthConfig) { a.AdminPassword = "Change_Me_Admin_Password" }},
		"hyphen spelling": {func(a *AuthConfig) {
			a.AdminPassword = "change-me-admin-password"
		}},
		// 42 characters: long enough to pass minJWTSecretLen, and absent from an
		// exact-match blacklist — the shape that made a copied .env.example
		// inherit a public JWT key.
		"jwt placeholder with suffix": {func(a *AuthConfig) {
			longValue := "CHANGE_ME_JWT_SECRET_" + strings.Repeat("x", 24)
			a.JWTSecret = longValue
		}},
		"jwt bare prefix": {func(a *AuthConfig) {
			longValue := "changeme-" + strings.Repeat("x", 32)
			a.JWTSecret = longValue
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			auth := validAuth()
			tc.mutate(&auth)
			cfg := validConfig()
			cfg.Auth = auth
			if err := cfg.validate(); err == nil {
				t.Fatalf("validate accepted placeholder: %+v", auth)
			}
		})
	}
}

func TestValidateAcceptsRealSecrets(t *testing.T) {
	cfg := validConfig()
	if err := cfg.validate(); err != nil {
		t.Fatalf("validate rejected non-placeholder secrets: %v", err)
	}
}

// The prefix rule must be anchored: a real secret that merely contains
// "change-me" somewhere is not a placeholder.
func TestWeakSecretPrefixIsAnchored(t *testing.T) {
	allowed := []string{
		"my-change-me-key-0123456789abcdef",
		"xchange-me-0123456789abcdefghij",
	}
	for _, v := range allowed {
		if isWeakSecret(v) {
			t.Fatalf("isWeakSecret(%q) = true, want false (prefix not anchored)", v)
		}
	}
	rejected := []string{"CHANGE_ME", "change-me", "CHANGEME", "changeme-later"}
	for _, v := range rejected {
		if !isWeakSecret(v) {
			t.Fatalf("isWeakSecret(%q) = false, want true", v)
		}
	}
}

func TestNormalizePlaceholder(t *testing.T) {
	cases := map[string]string{
		"CHANGE_ME_admin_password": "change-me-admin-password",
		"change-me":                "change-me",
		"  Change Me  ":            "change-me",
		"a__b":                     "a-b",
	}
	for in, want := range cases {
		if got := normalizePlaceholder(in); got != want {
			t.Fatalf("normalizePlaceholder(%q) = %q, want %q", in, got, want)
		}
	}
}
