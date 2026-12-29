package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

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

// subscribeFailureLimit bounds online guessing of the subscribe token
// (reaudit5 M5): the endpoint is public and a hit yields every node
// credential. 30 failures per IP per minute is far above any legitimate
// client's poll rate with a stale token, and far below a useful guessing
// rate against a >=16-char token. Success clears the IP's count, so a
// shared NAT address is only throttled while failures keep coming.
const (
	subscribeFailureLimit  = 30
	subscribeFailureWindow = time.Minute
	subscribeThrottleMax   = 4096
)

type subscribeThrottle struct {
	mu   sync.Mutex
	seen map[string]*subscribeFailures
}

type subscribeFailures struct {
	count int
	since time.Time
}

func newSubscribeThrottle() *subscribeThrottle {
	return &subscribeThrottle{seen: make(map[string]*subscribeFailures)}
}

// blocked reports whether ip is over the failure limit, and the
// Retry-After seconds when it is.
func (t *subscribeThrottle) blocked(ip string, now time.Time) (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.seen[ip]
	if e == nil || now.Sub(e.since) >= subscribeFailureWindow {
		return 0, false
	}
	if e.count < subscribeFailureLimit {
		return 0, false
	}
	retry := int(subscribeFailureWindow-now.Sub(e.since))/int(time.Second) + 1
	return retry, true
}

func (t *subscribeThrottle) fail(ip string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.seen[ip]
	if e == nil || now.Sub(e.since) >= subscribeFailureWindow {
		// Hard cap (reaudit5 cross-review M4): the old sweep only dropped
		// expired windows, so rotating source IPs inside one window grew
		// the map without bound. Expired entries go first; if the map is
		// still at cap, evict the oldest windows (they are closest to
		// expiry, so the guessing budget they lose is smallest) until
		// there is room. The cap is never exceeded after insert.
		if e == nil && len(t.seen) >= subscribeThrottleMax {
			for k, v := range t.seen {
				if now.Sub(v.since) >= subscribeFailureWindow {
					delete(t.seen, k)
				}
			}
			for len(t.seen) >= subscribeThrottleMax {
				oldestKey, found := "", false
				var oldest time.Time
				for k, v := range t.seen {
					if !found || v.since.Before(oldest) {
						oldestKey, oldest, found = k, v.since, true
					}
				}
				if !found {
					break
				}
				delete(t.seen, oldestKey)
			}
		}
		e = &subscribeFailures{since: now}
		t.seen[ip] = e
	}
	e.count++
}

func (t *subscribeThrottle) succeed(ip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.seen, ip)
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
	throttle := newSubscribeThrottle()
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
		// Verify before the blocked check (reaudit5 cross-review M4): a
		// correct token must pass and clear the count even while the IP
		// is over the failure limit — otherwise one NAT neighbour's
		// guessing (or a stale-token client) locks out every legitimate
		// client behind the same address for the whole window, and the
		// success that would clear it can never land. The compare is
		// constant-time over hashes, so checking first leaks nothing the
		// 401/429 split did not already reveal.
		tokenHash := sha256.Sum256([]byte(token))
		expectedHash := sha256.Sum256([]byte(exp))
		if subtle.ConstantTimeCompare(tokenHash[:], expectedHash[:]) == 1 {
			throttle.succeed(c.ClientIP())
			c.Next()
			return
		}
		if retry, blocked := throttle.blocked(c.ClientIP(), time.Now()); blocked {
			c.Header("Retry-After", strconv.Itoa(retry))
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "too many failed subscribe token attempts"})
			return
		}
		throttle.fail(c.ClientIP(), time.Now())
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid or missing subscribe token"})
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
