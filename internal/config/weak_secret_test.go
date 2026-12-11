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

// The shipped .env.example spells placeholders with underscores
// (CHANGE_ME_admin_password) while the blacklist used hyphens, so a plain
// lowercased compare never matched and the example values started a server
// whose admin password was public. Comparison now folds '_' and whitespace.
func TestValidateRejectsUnderscorePlaceholders(t *testing.T) {
	cases := map[string]struct {
		mutate func(*AuthConfig)
	}{
		"admin password": {func(a *AuthConfig) { a.AdminPassword = "CHANGE_ME_admin_password" }},
		"service secret": {func(a *AuthConfig) { a.ServiceSecret = "CHANGE_ME_service_secret" }},
		"mixed case":     {func(a *AuthConfig) { a.AdminPassword = "Change_Me_Admin_Password" }},
		"hyphen spelling": {func(a *AuthConfig) {
			a.AdminPassword = "change-me-admin-password"
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			auth := validAuth()
			tc.mutate(&auth)
			cfg := Config{Auth: auth}
			if err := cfg.validate(); err == nil {
				t.Fatalf("validate accepted placeholder %q", auth.AdminPassword)
			}
		})
	}
}

func TestValidateAcceptsRealSecrets(t *testing.T) {
	cfg := Config{Auth: validAuth()}
	if err := cfg.validate(); err != nil {
		t.Fatalf("validate rejected non-placeholder secrets: %v", err)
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
