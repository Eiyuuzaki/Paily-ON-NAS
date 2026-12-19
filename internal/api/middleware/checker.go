package middleware

import (
	"crypto/sha256"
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
	// Checker secrets in configuration order, stored as SHA-256 digests so
	// every comparison is over equal-length inputs (verify 7-10).
	//
	// A secret configured for two checkers is ambiguous: attributing its
	// submissions to the first entry silently mislabels the second checker's
	// results (audit 7-11). Ambiguous secrets are rejected outright until
	// the operator gives each checker its own secret.
	type checkerSecret struct {
		hash [sha256.Size]byte
		tag  string
	}
	var secrets []checkerSecret
	seen := make(map[[sha256.Size]byte]string, len(cfg.Checkers))
	ambiguous := make(map[[sha256.Size]byte]struct{})
	for _, entry := range cfg.Checkers {
		if entry.Secret == "" {
			continue
		}
		h := sha256.Sum256([]byte(entry.Secret))
		if other, dup := seen[h]; dup {
			log.Error().Str("tag", entry.Tag).Str("shares_with", other).
				Msg("checker auth: two checkers share a secret; submissions with it are rejected until each checker has its own")
			ambiguous[h] = struct{}{}
			kept := secrets[:0]
			for _, s := range secrets {
				if s.hash != h {
					kept = append(kept, s)
				}
			}
			secrets = kept
			continue
		}
		seen[h] = entry.Tag
		secrets = append(secrets, checkerSecret{hash: h, tag: entry.Tag})
	}
	var serviceHash [sha256.Size]byte
	serviceEnabled := false
	if cfg.Auth.ServiceSecret != "" {
		serviceHash = sha256.Sum256([]byte(cfg.Auth.ServiceSecret))
		if _, clash := seen[serviceHash]; clash {
			// The fallback secret must not double as a checker secret:
			// its submissions would be ambiguous between the checker tag
			// and "default" (audit 7-11).
			log.Error().Msg("checker auth: service secret duplicates a checker secret; the ambiguous secret is rejected")
			ambiguous[serviceHash] = struct{}{}
			kept := secrets[:0]
			for _, s := range secrets {
				if s.hash != serviceHash {
					kept = append(kept, s)
				}
			}
			secrets = kept
		} else {
			serviceEnabled = true
		}
	}

	return func(c *gin.Context) {
		token := extractBearer(c.GetHeader("Authorization"))
		if token == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing bearer token"})
			return
		}

		tokenHash := sha256.Sum256([]byte(token))
		if _, bad := ambiguous[tokenHash]; bad {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid token"})
			return
		}

		// Compare against every secret without stopping at the match, so
		// the work done does not reveal the matching position (verify 7-10).
		matchedTag := ""
		for _, s := range secrets {
			if subtle.ConstantTimeCompare(s.hash[:], tokenHash[:]) == 1 {
				matchedTag = s.tag
			}
		}
		serviceMatched := serviceEnabled &&
			subtle.ConstantTimeCompare(serviceHash[:], tokenHash[:]) == 1

		// 1. Checker-specific secret.
		if matchedTag != "" {
			c.Set(checkerTagKey, matchedTag)
			c.Next()
			return
		}

		// 2. Fallback: service secret, reported as the default tag.
		if serviceMatched {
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
	// The auth scheme is case-insensitive (RFC 9110); only the token is
	// case-sensitive (audit 7-10).
	parts := strings.Fields(authHeader)
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		return parts[1]
	}
	return ""
}
