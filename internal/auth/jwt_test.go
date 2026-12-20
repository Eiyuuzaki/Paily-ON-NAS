package auth

import (
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// Built at runtime so the literal is never a valid-looking key in source.
var signingKey = strings.Repeat("j", 40)

// A token issued for one purpose must not be accepted for the other: access
// tokens live 15 minutes, refresh tokens 7 days, so confusing them silently
// extends the reach of a stolen access token.
func TestTokenTypesAreNotInterchangeable(t *testing.T) {
	access, err := IssueAccessToken(signingKey, "")
	if err != nil {
		t.Fatalf("issue access: %v", err)
	}
	refresh, err := IssueRefreshToken(signingKey, "")
	if err != nil {
		t.Fatalf("issue refresh: %v", err)
	}

	if err := ParseAccessToken(signingKey, access, ""); err != nil {
		t.Fatalf("access token rejected by access parser: %v", err)
	}
	if err := ParseRefreshToken(signingKey, refresh, ""); err != nil {
		t.Fatalf("refresh token rejected by refresh parser: %v", err)
	}
	if err := ParseAccessToken(signingKey, refresh, ""); err == nil {
		t.Fatal("refresh token accepted as an access token")
	}
	if err := ParseRefreshToken(signingKey, access, ""); err == nil {
		t.Fatal("access token accepted as a refresh token")
	}
}

func TestTokenRejectsMissingExpiration(t *testing.T) {
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{TokenType: tokenTypeAccess, PwdEpoch: passwordEpoch(signingKey, "")})
	raw, err := tok.SignedString([]byte(signingKey))
	if err != nil {
		t.Fatal(err)
	}
	if err := ParseAccessToken(signingKey, raw, ""); err == nil {
		t.Fatal("token without exp was accepted")
	}
}

func TestTokenRejectsPasswordEpochChange(t *testing.T) {
	refresh, err := IssueRefreshToken(signingKey, "old-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := ParseRefreshToken(signingKey, refresh, "new-password"); err == nil {
		t.Fatal("refresh token survived password change")
	}
}

func TestTokenRejectsWrongSecret(t *testing.T) {
	access, err := IssueAccessToken(signingKey, "")
	if err != nil {
		t.Fatalf("issue access: %v", err)
	}
	if err := ParseAccessToken("another-secret-0123456789abcdef", access, ""); err == nil {
		t.Fatal("token signed with a different secret was accepted")
	}
}

func TestTokenRejectsTamperedPayload(t *testing.T) {
	access, err := IssueAccessToken(signingKey, "")
	if err != nil {
		t.Fatalf("issue access: %v", err)
	}
	parts := strings.Split(access, ".")
	if len(parts) != 3 {
		t.Fatalf("unexpected token shape: %q", access)
	}
	// Flip a character in the payload segment; the signature no longer matches.
	payload := []byte(parts[1])
	if payload[0] == 'A' {
		payload[0] = 'B'
	} else {
		payload[0] = 'A'
	}
	tampered := parts[0] + "." + string(payload) + "." + parts[2]
	if err := ParseAccessToken(signingKey, tampered, ""); err == nil {
		t.Fatal("tampered token was accepted")
	}
}

func TestTokenRejectsMalformedInput(t *testing.T) {
	for _, bad := range []string{"", "not-a-jwt", "a.b.c", "eyJhbGciOiJub25lIn0.e30."} {
		if err := ParseAccessToken(signingKey, bad, ""); err == nil {
			t.Fatalf("malformed token %q was accepted", bad)
		}
	}
}
