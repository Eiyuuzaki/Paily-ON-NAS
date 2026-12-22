package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

// loginMaxBody bounds the login request body: the form is one password field,
// so 4 KiB is generous, and anything larger is refused with 413 before parsing.
const loginMaxBody = 4 << 10

const (
	loginThrottleAfter = 5
	loginThrottleStep  = 30 * time.Second
	loginThrottleMax   = 5 * time.Minute
)

// loginBcryptSlots bounds concurrent bcrypt comparisons process-wide: the
// login endpoint is public, and bcrypt's cost makes unbounded concurrency
// a CPU amplifier (verify 9-S06). Plaintext logins do not take a slot.
var loginBcryptSlots = make(chan struct{}, 4)

// Handler handles auth-related HTTP endpoints.
type Handler struct {
	adminPassword string // plaintext; compared via bcrypt.CompareHashAndPassword
	jwtSecret     string
	throttle      *loginThrottle
	refreshMu     sync.Mutex
	usedRefresh   map[string]time.Time
}

// NewHandler creates an auth handler.
// adminPassword is the plaintext password from config; it is never stored in DB.
func NewHandler(adminPassword, jwtSecret string) *Handler {
	return &Handler{adminPassword: adminPassword, jwtSecret: jwtSecret, throttle: newLoginThrottle(), usedRefresh: make(map[string]time.Time)}
}

// loginThrottle is the in-process, single-instance brake on password guessing:
// after loginThrottleAfter consecutive failures from one client IP the login
// endpoint answers 429 with a growing Retry-After window. It is memory-only
// and clears on restart — acceptable for this single-node deployment, where
// the goal is to slow an online guessing loop, not to persist state; a
// multi-instance deployment would need a shared store. The map is bounded by
// evicting expired entries when it grows past 4096.
type loginThrottle struct {
	mu   sync.Mutex
	seen map[string]*loginThrottleEntry
}

type loginThrottleEntry struct {
	fails int
	until time.Time
}

func newLoginThrottle() *loginThrottle {
	return &loginThrottle{seen: make(map[string]*loginThrottleEntry)}
}

// acquire reserves one failure slot BEFORE the password is checked and
// returns how long the client is still locked out (0 = allowed). The old
// blocked()+fail() split let a concurrent burst all pass the gate before
// any failure landed (verify 9-S06). A successful login resets the entry;
// a cancelled validation releases the reservation via release().
func (t *loginThrottle) acquire(key string, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.seen) > 4096 {
		for k, v := range t.seen {
			if !now.Before(v.until) {
				delete(t.seen, k)
			}
		}
	}
	e := t.seen[key]
	if e == nil {
		e = &loginThrottleEntry{}
		t.seen[key] = e
	}
	if !e.until.IsZero() {
		if now.Before(e.until) {
			return e.until.Sub(now)
		}
		// Lockout expired: keep the failure count instead of resetting
		// it, so the next failure re-locks immediately with a grown
		// backoff rather than granting a fresh burst. (Resetting to
		// threshold-1 made every re-lock the same first-step window,
		// R10.) A successful login still clears the entry via reset.
		e.until = time.Time{}
	}
	e.fails++
	if e.fails >= loginThrottleAfter {
		backoff := time.Duration(e.fails-loginThrottleAfter+1) * loginThrottleStep
		if backoff > loginThrottleMax {
			backoff = loginThrottleMax
		}
		e.until = now.Add(backoff)
	}
	return 0
}

// release returns a reservation whose validation never produced a
// password verdict (client cancelled while queued for a bcrypt slot).
func (t *loginThrottle) release(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.seen[key]
	if e == nil {
		return
	}
	e.fails--
	// The released reservation produced no verdict, so it must not leave
	// a lock behind — including a grown re-lock past the threshold,
	// where fails stays >= loginThrottleAfter after the decrement.
	// Clearing unconditionally grants at most one further attempt, and
	// that attempt re-locks (grown) if it produces a failure verdict.
	e.until = time.Time{}
	if e.fails <= 0 {
		delete(t.seen, key)
	}
}

func (t *loginThrottle) reset(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.seen, key)
}

// bindLimitedJSON reads a JSON body under a byte ceiling and answers 413 when
// the ceiling is crossed; other errors take the normal 400 path. It returns
// true when a response has already been written.
func bindLimitedJSON(c *gin.Context, dst any, max int64) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, max)
	if err := c.ShouldBindJSON(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body too large"})
			return true
		}
		response.BadRequest(c, "invalid request body")
		return true
	}
	return false
}

// isBcryptHash reports whether s is a bcrypt hash rather than a plaintext
// password, so the two modes can be kept strictly separate.
func isBcryptHash(s string) bool {
	return strings.HasPrefix(s, "$2a$") ||
		strings.HasPrefix(s, "$2b$") ||
		strings.HasPrefix(s, "$2y$")
}

// compareLoginBcrypt waits for a global bcrypt slot or request
// cancellation. Once the comparison starts it cannot be interrupted;
// the wait is the cancellable part.
func compareLoginBcrypt(ctx context.Context, hash, password string) error {
	select {
	case loginBcryptSlots <- struct{}{}:
		defer func() { <-loginBcryptSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password))
}

type loginRequest struct {
	Password string `json:"password" binding:"required"`
}

type loginResponse struct {
	Token        string `json:"token"`
	RefreshToken string `json:"refresh_token"`
}

// Login handles POST /api/v1/auth/login.
func (h *Handler) Login(c *gin.Context) {
	key := c.ClientIP()

	var req loginRequest
	if bindLimitedJSON(c, &req, loginMaxBody) {
		return
	}
	if wait := h.throttle.acquire(key, time.Now()); wait > 0 {
		c.Header("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many failed login attempts, try again later"})
		return
	}

	// A bcrypt hash is compared as a hash only. The previous plaintext fallback
	// let anyone who obtained the hash log in by submitting the hash itself,
	// which defeats the point of storing a hash.
	if isBcryptHash(h.adminPassword) {
		if err := compareLoginBcrypt(c.Request.Context(), h.adminPassword, req.Password); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				// The client went away while queued; that is not a
				// failed password and must not feed the throttle.
				h.throttle.release(key)
				c.Status(http.StatusRequestTimeout)
				return
			}
			c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid password"})
			return
		}
	} else if subtle.ConstantTimeCompare([]byte(req.Password), []byte(h.adminPassword)) != 1 {
		// Plaintext config remains a development convenience only.
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid password"})
		return
	}
	h.throttle.reset(key)

	accessToken, err := IssueAccessToken(h.jwtSecret, h.adminPassword)
	if err != nil {
		response.InternalError(c, "failed to issue token")
		return
	}
	refreshToken, err := IssueRefreshToken(h.jwtSecret, h.adminPassword)
	if err != nil {
		response.InternalError(c, "failed to issue refresh token")
		return
	}

	c.JSON(http.StatusOK, loginResponse{Token: accessToken, RefreshToken: refreshToken})
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token" binding:"required"`
}

// pruneUsedRefreshLocked removes refresh token IDs whose tokens have expired,
// bounding usedRefresh by the number of refreshes inside one token lifetime
// instead of growing for the process lifetime. The caller must hold refreshMu.
func (h *Handler) pruneUsedRefreshLocked(now time.Time) {
	for jti, expiresAt := range h.usedRefresh {
		if !expiresAt.After(now) {
			delete(h.usedRefresh, jti)
		}
	}
}

// unmarkUsedRefresh rolls back the used-mark when issuing the replacement
// tokens fails: no token reached the client, so the presented refresh
// token must remain usable for a retry instead of being burned (R10).
func (h *Handler) unmarkUsedRefresh(jti string) {
	h.refreshMu.Lock()
	defer h.refreshMu.Unlock()
	delete(h.usedRefresh, jti)
}

// Refresh handles POST /api/v1/auth/refresh.
func (h *Handler) Refresh(c *gin.Context) {
	var req refreshRequest
	if bindLimitedJSON(c, &req, loginMaxBody) {
		return
	}

	jti, expiresAt, err := refreshTokenIDAndExpiry(h.jwtSecret, req.RefreshToken, h.adminPassword)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired refresh token"})
		return
	}
	h.refreshMu.Lock()
	h.pruneUsedRefreshLocked(time.Now())
	if _, used := h.usedRefresh[jti]; used {
		h.refreshMu.Unlock()
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired refresh token"})
		return
	}
	h.usedRefresh[jti] = expiresAt
	h.refreshMu.Unlock()

	accessToken, err := IssueAccessToken(h.jwtSecret, h.adminPassword)
	if err != nil {
		h.unmarkUsedRefresh(jti)
		response.InternalError(c, "failed to issue token")
		return
	}

	refreshToken, err := IssueRefreshToken(h.jwtSecret, h.adminPassword)
	if err != nil {
		h.unmarkUsedRefresh(jti)
		response.InternalError(c, "failed to issue refresh token")
		return
	}
	c.JSON(http.StatusOK, gin.H{"token": accessToken, "refresh_token": refreshToken})
}
