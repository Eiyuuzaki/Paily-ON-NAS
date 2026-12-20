package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	accessTokenDuration  = 15 * time.Minute
	refreshTokenDuration = 7 * 24 * time.Hour
)

type tokenType string

const (
	tokenTypeAccess  tokenType = "access"
	tokenTypeRefresh tokenType = "refresh"
)

type claims struct {
	TokenType tokenType `json:"token_type"`
	PwdEpoch  string    `json:"pwd_epoch"`
	jwt.RegisteredClaims
}

func passwordEpoch(secret, password string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(password))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func IssueAccessToken(secret, adminPassword string) (string, error) {
	return signToken(secret, tokenTypeAccess, accessTokenDuration, adminPassword)
}

// IssueRefreshToken creates a signed JWT refresh token valid for 7 days.
func IssueRefreshToken(secret, adminPassword string) (string, error) {
	return signToken(secret, tokenTypeRefresh, refreshTokenDuration, adminPassword)
}

func signToken(secret string, tt tokenType, dur time.Duration, password string) (string, error) {
	now := time.Now()
	c := claims{
		TokenType: tt,
		PwdEpoch:  passwordEpoch(secret, password),
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(dur)),
		},
	}
	if tt == tokenTypeRefresh {
		jti := make([]byte, 16)
		if _, err := rand.Read(jti); err != nil {
			return "", err
		}
		c.ID = hex.EncodeToString(jti)
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, c)
	return tok.SignedString([]byte(secret))
}

func ParseAccessToken(secret, tokenStr, adminPassword string) error {
	return parseToken(secret, tokenStr, tokenTypeAccess, adminPassword)
}

// ParseRefreshToken validates a JWT and returns nil if it is a valid refresh token.
func ParseRefreshToken(secret, tokenStr, adminPassword string) error {
	return parseToken(secret, tokenStr, tokenTypeRefresh, adminPassword)
}

func refreshTokenIDAndExpiry(secret, tokenStr, password string) (string, time.Time, error) {
	c := &claims{}
	if err := parseTokenInto(secret, tokenStr, c); err != nil {
		return "", time.Time{}, err
	}
	if c.TokenType != tokenTypeRefresh || c.ID == "" {
		return "", time.Time{}, errors.New("invalid refresh token")
	}
	if c.PwdEpoch != passwordEpoch(secret, password) {
		return "", time.Time{}, errors.New("password epoch mismatch")
	}
	expiresAt := time.Now().Add(refreshTokenDuration)
	if c.ExpiresAt != nil {
		expiresAt = c.ExpiresAt.Time
	}
	return c.ID, expiresAt, nil
}

func refreshTokenID(secret, tokenStr, password string) (string, error) {
	jti, _, err := refreshTokenIDAndExpiry(secret, tokenStr, password)
	return jti, err
}

func parseToken(secret, tokenStr string, expected tokenType, password string) error {
	c := &claims{}
	if err := parseTokenInto(secret, tokenStr, c); err != nil {
		return err
	}
	if c.TokenType != expected {
		return fmt.Errorf("wrong token type: got %q, want %q", c.TokenType, expected)
	}
	if c.PwdEpoch == "" || c.PwdEpoch != passwordEpoch(secret, password) {
		return errors.New("password epoch mismatch")
	}
	return nil
}

func parseTokenInto(secret, tokenStr string, c *claims) error {
	tok, err := jwt.ParseWithClaims(tokenStr, c, func(t *jwt.Token) (any, error) {
		// Tokens are minted with HS256 only; accepting any HMAC member would
		// let a header claim HS384/512 and bypass nothing today, but pinning
		// the algorithm keeps parse and mint in lockstep.
		if t.Method != jwt.SigningMethodHS256 {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return []byte(secret), nil
	}, jwt.WithExpirationRequired())
	if err != nil {
		return err
	}
	if !tok.Valid {
		return errors.New("invalid token")
	}
	return nil
}
