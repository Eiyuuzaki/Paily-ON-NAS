package middleware

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
)

const checkerTagKey = "checker_tag"

// CheckerTagMiddleware authenticates checker submissions and injects the
// checker_tag into the gin context.
//
// Authentication priority:
//  1. Bearer token matches a cfg.Checkers entry → inject that entry's tag.
//  2. Bearer token matches cfg.Auth.ServiceSecret → tag = "default".
//  3. Neither matches → 401 Unauthorized.
func CheckerTagMiddleware(cfg *config.Config) gin.HandlerFunc {
	// Checker secrets in configuration order. A map keyed by secret let two
	// checkers that share one overwrite each other without a word, and its
	// lookup compares strings byte by byte and stops at the first difference,
	// which tells an attacker how much of a wrong token was right.
	type checkerSecret struct{ secret, tag string }
	var secrets []checkerSecret
	seen := make(map[string]string, len(cfg.Checkers))
	for _, entry := range cfg.Checkers {
		if entry.Secret == "" {
			continue
		}
		if other, dup := seen[entry.Secret]; dup {
			log.Warn().Str("tag", entry.Tag).Str("shares_with", other).
				Msg("checker auth: two checkers share a secret; the first one keeps it")
			continue
		}
		seen[entry.Secret] = entry.Tag
		secrets = append(secrets, checkerSecret{secret: entry.Secret, tag: entry.Tag})
	}
	serviceSecret := cfg.Auth.ServiceSecret

	return func(c *gin.Context) {
		token := extractBearer(c.GetHeader("Authorization"))
		if token == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing bearer token"})
			return
		}

		// 1. Checker-specific secret.
		for _, s := range secrets {
			if subtle.ConstantTimeCompare([]byte(s.secret), []byte(token)) == 1 {
				c.Set(checkerTagKey, s.tag)
				c.Next()
				return
			}
		}

		// 2. Fallback: service secret, reported as the default tag.
		if serviceSecret != "" && subtle.ConstantTimeCompare([]byte(serviceSecret), []byte(token)) == 1 {
			c.Set(checkerTagKey, "default")
			c.Next()
			return
		}

		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid token"})
	}
}

// CheckerTagFromCtx reads the checker tag injected by CheckerTagMiddleware.
// Returns "default" if the context value is absent or empty.
func CheckerTagFromCtx(c *gin.Context) string {
	tag, _ := c.Get(checkerTagKey)
	if s, ok := tag.(string); ok && s != "" {
		return s
	}
	return "default"
}

func extractBearer(authHeader string) string {
	const prefix = "Bearer "
	if strings.HasPrefix(authHeader, prefix) {
		return strings.TrimPrefix(authHeader, prefix)
	}
	return ""
}
