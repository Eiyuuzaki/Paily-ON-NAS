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
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// loginMaxBody bounds the login request body: the form is one password field,
// so 4 KiB is generous, and anything larger is refused with 413 before parsing.
const loginMaxBody = 4 << 10

const (
	loginThrottleAfter = 5
	loginThrottleStep  = 30 * time.Second
	loginThrottleMax   = 5 * time.Minute
	// loginThrottleMaxEntries bounds the throttle map; cleanup evicts by
	// last activity once it grows past this (R11).
	loginThrottleMaxEntries = 4096
	// loginThrottleIdle is how long an entry may sit untouched, with its
	// lockout expired, before cleanup drops it ahead of fresher entries.
	loginThrottleIdle = loginThrottleMax + loginThrottleStep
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
	// db, when set, persists used refresh JTIs; nil falls back to the
	// package store, then to the in-memory map.
	db *gorm.DB
}

var (
	refreshStoreMu sync.RWMutex
	refreshStore   *gorm.DB
)

// UseRefreshTokenStore enables durable used-refresh-token tracking (R11):
// a consumed JTI is recorded in the database until the token expires, so
// a restart cannot resurrect a rotated refresh token. It is a
// package-level setter because the handler is constructed in wiring code
// that does not pass the database to NewHandler; main calls this once
// after opening the DB. Without it, Refresh keeps the in-memory behavior.
func UseRefreshTokenStore(db *gorm.DB) error {
	if db == nil {
		return errors.New("auth: nil refresh token store")
	}
	if err := db.AutoMigrate(&model.UsedRefreshToken{}); err != nil {
		return err
	}
	refreshStoreMu.Lock()
	refreshStore = db
	refreshStoreMu.Unlock()
	return nil
}

func (h *Handler) refreshDB() *gorm.DB {
	if h.db != nil {
		return h.db
	}
	refreshStoreMu.RLock()
	defer refreshStoreMu.RUnlock()
	return refreshStore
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
// multi-instance deployment would need a shared store. The map is bounded
// by activity-time eviction once it grows past loginThrottleMaxEntries
// (R11): the old cleanup only dropped entries whose lockout had expired,
// so rotating-IP lockouts (until in the future) grew it without bound.
type loginThrottle struct {
	mu                sync.Mutex
	seen              map[string]*loginThrottleEntry
	nextReservationID uint64
}

type loginThrottleEntry struct {
	fails int
	until time.Time
	// untilBy is the reservation that set the current lockout; only its
	// release may clear the lock (R11).
	untilBy uint64
	// reservations holds outstanding (no verdict yet) reservation IDs.
	reservations map[uint64]struct{}
	lastActivity time.Time
}

func newLoginThrottle() *loginThrottle {
	return &loginThrottle{seen: make(map[string]*loginThrottleEntry)}
}

// acquire reserves one failure slot BEFORE the password is checked and
// returns how long the client is still locked out (0 = allowed) plus the
// reservation ID identifying this attempt (0 when locked out: no
// reservation taken). The old blocked()+fail() split let a concurrent
// burst all pass the gate before any failure landed (verify 9-S06). A
// successful login resets the entry; a verdict settles the reservation
// via settle(); a cancelled validation releases it via release().
func (t *loginThrottle) acquire(key string, now time.Time) (time.Duration, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.seen[key]
	if e == nil {
		// Evict before inserting: cleanup after insert protects the
		// new key and leaves the map one over its cap.
		t.cleanupLocked(key, now)
		e = &loginThrottleEntry{reservations: make(map[uint64]struct{})}
		t.seen[key] = e
	}
	e.lastActivity = now
	t.cleanupLocked(key, now)
	if !e.until.IsZero() {
		if now.Before(e.until) {
			return e.until.Sub(now), 0
		}
		// Lockout expired: keep the failure count instead of resetting
		// it, so the next failure re-locks immediately with a grown
		// backoff rather than granting a fresh burst. (Resetting to
		// threshold-1 made every re-lock the same first-step window,
		// R10.) A successful login still clears the entry via reset.
		e.until = time.Time{}
		e.untilBy = 0
	}
	e.fails++
	t.nextReservationID++
	if t.nextReservationID == 0 {
		t.nextReservationID++
	}
	id := t.nextReservationID
	if e.reservations == nil {
		e.reservations = make(map[uint64]struct{})
	}
	e.reservations[id] = struct{}{}
	if e.fails >= loginThrottleAfter {
		backoff := time.Duration(e.fails-loginThrottleAfter+1) * loginThrottleStep
		if backoff > loginThrottleMax {
			backoff = loginThrottleMax
		}
		e.until = now.Add(backoff)
		e.untilBy = id
	}
	return 0, id
}

// cleanupLocked bounds the throttle map by last activity (R11). Entries
// idle past loginThrottleIdle whose lockout already expired go first; if
// the map is still over cap, least-recently-active entries are evicted
// down to the cap. The current key is never evicted. Caller holds t.mu.
func (t *loginThrottle) cleanupLocked(current string, now time.Time) {
	if len(t.seen) <= loginThrottleMaxEntries {
		return
	}
	for k, v := range t.seen {
		if k == current {
			continue
		}
		if !now.Before(v.until) && now.Sub(v.lastActivity) > loginThrottleIdle && len(v.reservations) == 0 {
			delete(t.seen, k)
		}
	}
	for len(t.seen) > loginThrottleMaxEntries {
		// Prefer evicting entries with no live lockout and no unsettled
		// reservation (cross-review R11): unconditional LRU eviction let
		// key rotation flush a locked entry and reset its failure count.
		// Only when every candidate is locked/reserved does the oldest
		// go anyway, so the map stays bounded.
		oldestKey, found := "", false
		var oldest time.Time
		for _, protected := range []bool{false, true} {
			for k, v := range t.seen {
				if k == current {
					continue
				}
				if !protected && (now.Before(v.until) || len(v.reservations) > 0) {
					continue
				}
				if !found || v.lastActivity.Before(oldest) {
					oldestKey, oldest, found = k, v.lastActivity, true
				}
			}
			if found {
				break
			}
		}
		if !found {
			return
		}
		delete(t.seen, oldestKey)
	}
}

// release returns a reservation whose validation never produced a
// password verdict (client cancelled while queued for a bcrypt slot).
// The reservation ID is the identity check (R11): a stale, duplicate or
// unknown ID — including one belonging to a concurrent attempt from the
// same IP — is a no-op. A lock set by another reservation is also cleared
// when the failed and in-flight total falls below the threshold: it then
// has no basis and must not make a legitimate administrator receive 429.
func (t *loginThrottle) release(key string, reservation uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if reservation == 0 {
		return
	}
	e := t.seen[key]
	if e == nil {
		return
	}
	if _, ok := e.reservations[reservation]; !ok {
		return
	}
	delete(e.reservations, reservation)
	e.fails--
	// A lock may have been set by another reservation. Once cancellation
	// brings the failed and in-flight total below the threshold, the lock
	// has no basis and must be cleared, or a legitimate administrator
	// receives 429. Otherwise, only the reservation that set the lockout
	// may clear it, preserving the grown re-lock behavior.
	if e.untilBy == reservation || e.fails < loginThrottleAfter {
		e.until = time.Time{}
		e.untilBy = 0
	}
	if e.fails <= 0 && len(e.reservations) == 0 {
		delete(t.seen, key)
	}
}

// settle consumes a reservation that produced a password verdict: the
// failure count and any lockout it set stand, only the outstanding-ID
// bookkeeping is dropped so the set cannot grow per failed attempt.
func (t *loginThrottle) settle(key string, reservation uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.seen[key]; e != nil {
		delete(e.reservations, reservation)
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
	wait, reservation := h.throttle.acquire(key, time.Now())
	if wait > 0 {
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
				h.throttle.release(key, reservation)
				c.Status(http.StatusRequestTimeout)
				return
			}
			h.throttle.settle(key, reservation)
			c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid password"})
			return
		}
	} else if subtle.ConstantTimeCompare([]byte(req.Password), []byte(h.adminPassword)) != 1 {
		// Plaintext config remains a development convenience only.
		h.throttle.settle(key, reservation)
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

// claimUsedRefresh consumes jti exactly once. With a database the
// primary-key conflict is the atomic claim and expired rows are pruned
// first, bounding the table by refreshes inside one token lifetime;
// without one the in-memory map keeps the old behavior.
func (h *Handler) claimUsedRefresh(ctx context.Context, jti string, expiresAt, now time.Time) (bool, error) {
	// A token that expired between parsing and claiming must not be
	// consumed: its used-mark would itself already be expired, so a
	// concurrent replay arriving after the prune would claim the same
	// JTI a second time and rotation would issue two token pairs for
	// one refresh token (R12/A-4).
	if !expiresAt.After(now) {
		return false, nil
	}
	if db := h.refreshDB(); db != nil {
		db = db.WithContext(ctx)
		if err := db.Where("expires_at <= ?", now).
			Delete(&model.UsedRefreshToken{}).Error; err != nil {
			return false, err
		}
		row := model.UsedRefreshToken{JTI: jti, ExpiresAt: expiresAt, CreatedAt: now}
		res := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
		if res.Error != nil {
			return false, res.Error
		}
		if res.RowsAffected == 0 {
			return false, nil
		}
		if !expiresAt.After(time.Now()) {
			h.unmarkUsedRefresh(jti)
			return false, nil
		}
		return true, nil
	}
	h.refreshMu.Lock()
	defer h.refreshMu.Unlock()
	// Re-evaluate expiry after taking the lock: the caller's now may be stale
	// while waiting, and a used-mark must not outlive its token (R14/A2-1).
	now = time.Now()
	if !expiresAt.After(now) {
		return false, nil
	}
	h.pruneUsedRefreshLocked(now)
	if _, used := h.usedRefresh[jti]; used {
		return false, nil
	}
	h.usedRefresh[jti] = expiresAt
	return true, nil
}

// unmarkUsedRefresh rolls back the used-mark when issuing the replacement
// tokens fails: no token reached the client, so the presented refresh
// token must remain usable for a retry instead of being burned (R10).
func (h *Handler) unmarkUsedRefresh(jti string) {
	h.refreshMu.Lock()
	delete(h.usedRefresh, jti)
	h.refreshMu.Unlock()
	if db := h.refreshDB(); db != nil {
		// Background context: the request may already be cancelled, and
		// that must not strand the rollback.
		if err := db.WithContext(context.Background()).
			Where("jti = ?", jti).Delete(&model.UsedRefreshToken{}).Error; err != nil {
			log.Warn().Err(err).Msg("auth: failed to roll back used refresh token mark")
		}
	}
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
	claimed, err := h.claimUsedRefresh(c.Request.Context(), jti, expiresAt, time.Now())
	if err != nil {
		// Fail closed: issuing tokens without recording the consumed
		// JTI would make the presented token replayable.
		log.Error().Err(err).Msg("auth: failed to record used refresh token")
		response.InternalError(c, "failed to record refresh token")
		return
	}
	if !claimed {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired refresh token"})
		return
	}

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
