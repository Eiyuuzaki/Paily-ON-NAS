package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func openAuthTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	db, err := gorm.Open(sqlite.Open("file:"+name+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sql db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.UsedRefreshToken{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func performRefreshRequest(t *testing.T, h *Handler, token string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	body, err := json.Marshal(refreshRequest{RefreshToken: token})
	if err != nil {
		t.Fatalf("marshal refresh request: %v", err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	h.Refresh(c)
	return w
}

func TestRefreshUsedTokenPersistsAcrossHandlers(t *testing.T) {
	db := openAuthTestDB(t)
	const password = "admin-password"
	const secret = "jwt-secret"

	refreshToken, err := IssueRefreshToken(secret, password)
	if err != nil {
		t.Fatalf("issue refresh token: %v", err)
	}

	h1 := NewHandler(password, secret)
	h1.db = db
	h2 := NewHandler(password, secret)
	h2.db = db

	if len(h2.usedRefresh) != 0 {
		t.Fatalf("second handler unexpectedly has in-memory used refresh entries")
	}
	if w := performRefreshRequest(t, h1, refreshToken); w.Code != http.StatusOK {
		t.Fatalf("first refresh status=%d body=%s, want 200", w.Code, w.Body.String())
	}
	if len(h2.usedRefresh) != 0 {
		t.Fatalf("second handler's memory map should still be empty")
	}
	if w := performRefreshRequest(t, h2, refreshToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("reused refresh status=%d body=%s, want 401", w.Code, w.Body.String())
	}
}

func TestRefreshPrunesExpiredUsedTokens(t *testing.T) {
	db := openAuthTestDB(t)
	const password = "admin-password"
	const secret = "jwt-secret"
	now := time.Now()

	expired := model.UsedRefreshToken{
		JTI:       "expired-prune-test",
		ExpiresAt: now.Add(-time.Minute),
		CreatedAt: now.Add(-time.Hour),
	}
	if err := db.Create(&expired).Error; err != nil {
		t.Fatalf("seed expired row: %v", err)
	}

	refreshToken, err := IssueRefreshToken(secret, password)
	if err != nil {
		t.Fatalf("issue refresh token: %v", err)
	}
	h := NewHandler(password, secret)
	h.db = db

	if w := performRefreshRequest(t, h, refreshToken); w.Code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s, want 200", w.Code, w.Body.String())
	}
	var count int64
	if err := db.Model(&model.UsedRefreshToken{}).Where("jti = ?", expired.JTI).Count(&count).Error; err != nil {
		t.Fatalf("count expired row: %v", err)
	}
	if count != 0 {
		t.Fatalf("expired used-refresh row count=%d, want 0", count)
	}
}

func TestLoginThrottleEvictionBound(t *testing.T) {
	th := newLoginThrottle()
	now := time.Now()

	const staleKey = "stale-idle"
	th.seen[staleKey] = &loginThrottleEntry{
		fails:        1,
		lastActivity: now.Add(-(loginThrottleIdle + time.Second)),
	}
	// Oldest entry of all, but actively locked: key rotation must not
	// flush it while unlocked entries can be evicted (cross-review R11).
	const lockedKey = "locked-oldest"
	th.seen[lockedKey] = &loginThrottleEntry{
		fails:        loginThrottleAfter,
		until:        now.Add(time.Minute),
		lastActivity: now.Add(-time.Hour),
	}
	for i := 0; i < loginThrottleMaxEntries+20; i++ {
		th.seen[fmt.Sprintf("recent-%d", i)] = &loginThrottleEntry{
			fails:        1,
			lastActivity: now.Add(-time.Duration(i) * time.Millisecond),
		}
	}

	wait, reservation := th.acquire("current", now)
	if wait != 0 || reservation == 0 {
		t.Fatalf("acquire current: wait=%v reservation=%d", wait, reservation)
	}
	if len(th.seen) > loginThrottleMaxEntries {
		t.Fatalf("throttle map size=%d, want <= %d", len(th.seen), loginThrottleMaxEntries)
	}
	if _, ok := th.seen["current"]; !ok {
		t.Fatal("current key was evicted")
	}
	if _, ok := th.seen[staleKey]; ok {
		t.Fatal("idle stale-lockout entry was not evicted")
	}
	if _, ok := th.seen[lockedKey]; !ok {
		t.Fatal("actively locked entry was evicted by key rotation")
	}
}

func TestLoginThrottleReleaseIdentity(t *testing.T) {
	th := newLoginThrottle()
	now := time.Now()

	ids := make([]uint64, 0, loginThrottleAfter)
	for i := 0; i < loginThrottleAfter; i++ {
		wait, id := th.acquire("k", now)
		if wait != 0 || id == 0 {
			t.Fatalf("acquire %d: wait=%v id=%d", i, wait, id)
		}
		ids = append(ids, id)
	}
	if wait, id := th.acquire("k", now); wait <= 0 || id != 0 {
		t.Fatalf("blocked acquire: wait=%v id=%d, want wait>0 id=0", wait, id)
	}

	// The last reservation set the lockout. Releasing ids[0] decrements
	// fails to 4, below the threshold, and clears the lockout.
	th.release("k", ids[0])
	e := th.seen["k"]
	if e == nil {
		t.Fatal("entry disappeared after releasing non-lock-setting reservation")
	}
	if e.fails != loginThrottleAfter-1 {
		t.Fatalf("fails=%d, want %d", e.fails, loginThrottleAfter-1)
	}
	if !e.until.IsZero() || e.untilBy != 0 {
		t.Fatalf("release left until=%v untilBy=%d", e.until, e.untilBy)
	}

	// Duplicate and unknown reservation IDs are no-ops.
	th.release("k", ids[0])
	th.release("k", 999999)
	if e.fails != loginThrottleAfter-1 {
		t.Fatalf("stale/unknown release changed fails to %d", e.fails)
	}
	if !e.until.IsZero() || e.untilBy != 0 {
		t.Fatalf("stale/unknown release changed until=%v untilBy=%d", e.until, e.untilBy)
	}

	// Releasing the reservation that set the lockout clears it.
	th.release("k", ids[len(ids)-1])
	e = th.seen["k"]
	if e == nil {
		t.Fatal("entry disappeared after releasing lock-setting reservation")
	}
	if !e.until.IsZero() || e.untilBy != 0 {
		t.Fatalf("lock-setting release left until=%v untilBy=%d", e.until, e.untilBy)
	}
	if e.fails != loginThrottleAfter-2 {
		t.Fatalf("fails=%d, want %d", e.fails, loginThrottleAfter-2)
	}
}

// R11: the package-level store main wires up is what a handler built
// without a DB (the production construction) actually claims against.
func TestUseRefreshTokenStoreWiresHandlers(t *testing.T) {
	db := openAuthTestDB(t)
	if err := UseRefreshTokenStore(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		refreshStoreMu.Lock()
		refreshStore = nil
		refreshStoreMu.Unlock()
	})
	const password = "admin-password"
	const secret = "jwt-secret"
	refreshToken, err := IssueRefreshToken(secret, password)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(password, secret) // no h.db: package store path
	if w := performRefreshRequest(t, h, refreshToken); w.Code != http.StatusOK {
		t.Fatalf("first refresh status=%d body=%s, want 200", w.Code, w.Body.String())
	}
	if w := performRefreshRequest(t, NewHandler(password, secret), refreshToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("reused refresh status=%d body=%s, want 401", w.Code, w.Body.String())
	}
}
