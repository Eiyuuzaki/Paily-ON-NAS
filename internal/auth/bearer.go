package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// AdminJWTMiddleware validates the Bearer JWT for admin endpoints.
// Requires the secret and current administrator password to be injected at server startup.
func AdminJWTMiddleware(jwtSecret, adminPassword string) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := bearerToken(c)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing bearer token"})
			return
		}
		if err := ParseAccessToken(jwtSecret, token, adminPassword); err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired token"})
			return
		}
		c.Next()
	}
}

// ServiceBearerMiddleware validates the shared service secret for fetcher/checker.
func ServiceBearerMiddleware(serviceSecret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := bearerToken(c)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing bearer token"})
			return
		}
		tokenHash := sha256.Sum256([]byte(token))
		secretHash := sha256.Sum256([]byte(serviceSecret))
		if subtle.ConstantTimeCompare(tokenHash[:], secretHash[:]) != 1 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid service secret"})
			return
		}
		c.Next()
	}
}

// AdminOrServiceMiddleware accepts an administrator JWT or a service credential.
// Use it only for routes that are intentionally shared with service clients.
func AdminOrServiceMiddleware(jwtSecret, adminPassword, serviceSecret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := bearerToken(c)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing bearer token"})
			return
		}
		tokenHash := sha256.Sum256([]byte(token))
		secretHash := sha256.Sum256([]byte(serviceSecret))
		if subtle.ConstantTimeCompare(tokenHash[:], secretHash[:]) == 1 {
			c.Next()
			return
		}
		if err := ParseAccessToken(jwtSecret, token, adminPassword); err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired token"})
			return
		}
		c.Next()
	}
}

// SubscribeTokenMiddleware guards the subscription endpoints. A subscription
// body contains usable node credentials, so an exposed port leaks them. The
// token may be supplied as ?token= or as a Bearer header, which keeps normal
// Clash clients working (they can use the full URL).
// expected is a provider so the panel can rotate the token at runtime
// (configs-table backed) without a core restart.
//
// With no token configured the endpoints answer 401 by default
// (auth.subscribe_require_token defaults true in the binary, not only in
// compose). Only an explicit subscribe_require_token=false keeps them
// open, for an operator who deliberately runs credential-free on a
// private network; that exposure is announced once at startup (main.go).
func SubscribeTokenMiddleware(expected func(context.Context) (string, error), requireToken bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		// The subscription URL carries the token in its query string; a browser
		// that opens it (or any copy of it) must not leak the token via Referer
		// on navigation the page might trigger.
		c.Header("Referrer-Policy", "no-referrer")
		exp, err := expected(c.Request.Context())
		if err != nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "subscription settings unavailable"})
			return
		}
		if exp == "" {
			if requireToken {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
					"error": "subscription is disabled: auth.subscribe_require_token is on but no subscribe token is configured",
				})
				return
			}
			c.Next()
			return
		}
		token := c.Query("token")
		if token == "" {
			if h, ok := bearerToken(c); ok {
				token = h
			}
		}
		tokenHash := sha256.Sum256([]byte(token))
		expectedHash := sha256.Sum256([]byte(exp))
		if subtle.ConstantTimeCompare(tokenHash[:], expectedHash[:]) != 1 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid or missing subscribe token"})
			return
		}
		c.Next()
	}
}

// bearerToken extracts the raw token from "Authorization: Bearer <token>".
func bearerToken(c *gin.Context) (string, bool) {
	header := c.GetHeader("Authorization")
	if header == "" {
		return "", false
	}
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	token := strings.TrimSpace(parts[1])
	// An empty token must never be treated as a credential: comparing it to an
	// empty service secret would otherwise authenticate the caller.
	if token == "" {
		return "", false
	}
	return token, true
}
