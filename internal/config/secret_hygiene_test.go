package config

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// 9-F08: a secret carrying leading/trailing whitespace would pass the trimmed
// checks and then match no presented token — startup refuses it.
func TestValidateRejectsWhitespaceSecrets(t *testing.T) {
	cases := map[string]func(*AuthConfig){
		"jwt":     func(a *AuthConfig) { a.JWTSecret = strings.Repeat("k", 32) + " " },
		"service": func(a *AuthConfig) { a.ServiceSecret = strings.Repeat("s", 20) + " " },
		"admin":   func(a *AuthConfig) { a.AdminPassword = strings.Repeat("a", 20) + "\n" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			auth := validAuth()
			mutate(&auth)
			cfg := validConfig()
			cfg.Auth = auth
			if err := cfg.validate(); err == nil {
				t.Fatalf("validate accepted a whitespace-bearing %s secret", name)
			}
		})
	}
}

// 9-F09: a bcrypt-prefixed admin password that is not a valid hash would block
// every login at CompareHashAndPassword — startup must say so instead.
func TestValidateRejectsMalformedBcryptHash(t *testing.T) {
	auth := validAuth()
	auth.AdminPassword = fmt.Sprintf("$2a$10$%s", strings.Repeat("x", 5))
	cfg := validConfig()
	cfg.Auth = auth
	if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), "auth.admin_password is a malformed bcrypt hash") {
		t.Fatalf("validate() = %v, want malformed bcrypt hash error", err)
	}
}

func TestValidateAcceptsValidBcryptHash(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("secret-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	hashStr := string(hash)
	auth := validAuth()
	auth.AdminPassword = hashStr
	cfg := validConfig()
	cfg.Auth = auth
	if err := cfg.validate(); err != nil {
		t.Fatalf("validate rejected a valid bcrypt hash: %v", err)
	}
}

// R10: bcrypt.Cost parses only the prefix, so a hash truncated by one
// character (59 chars) or carrying a non-alphabet salt character passed
// startup validation yet could never match at login. Both must be refused
// as malformed; the intact hash must still pass.
func TestValidateRejectsTruncatedOrOffAlphabetBcryptHash(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("secret-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	full := string(hash)
	badSalt := []byte(full)
	badSalt[10] = '!'
	cases := map[string]string{
		"truncated by one":  full[:len(full)-1],
		"off-alphabet salt": string(badSalt),
	}
	for name, admin := range cases {
		t.Run(name, func(t *testing.T) {
			auth := validAuth()
			auth.AdminPassword = admin
			cfg := validConfig()
			cfg.Auth = auth
			if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), "auth.admin_password is a malformed bcrypt hash") {
				t.Fatalf("validate() = %v, want malformed bcrypt hash error", err)
			}
		})
	}
}
