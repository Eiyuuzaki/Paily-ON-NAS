package handler

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

const subscribeTokenKey = "subscribe_token"
const extAccessHostKey = "extaccess_public_host"

// SubscribeTokenManager is the runtime source of truth for the subscription
// access token. The yaml value (auth.subscribe_token) is the boot-time
// fallback: if the configs table has no row yet it is seeded from yaml, after
// which the panel owns the value. Reads are cached for 10s so the hot
// subscription path does not hit the database on every request.
type tokenSnapshot struct {
	value string
	until time.Time
}

type SubscribeTokenManager struct {
	db      *gorm.DB
	yamlVal string
	mu      sync.Mutex
	snap    atomic.Pointer[tokenSnapshot]
}

func NewSubscribeTokenManager(db *gorm.DB, yamlVal string) *SubscribeTokenManager {
	return &SubscribeTokenManager{db: db, yamlVal: yamlVal}
}

// Get distinguishes an explicitly open subscription from an unavailable
// configuration store. Serialize cache misses with rotation, so an older read
// cannot publish its result after Set has returned.
func (m *SubscribeTokenManager) Get() (string, error) {
	return m.GetContext(context.Background())
}

// tokenStaleGrace bounds how long an expired snapshot may still answer
// while a refresh is in flight or failing. It is deliberately short: this
// is an auth credential, so a rotation must take effect promptly once the
// DB is reachable again, but a slow query must not stall every
// subscription request behind the refresh mutex (reaudit5 concurrency M3).
const tokenStaleGrace = 2 * time.Minute

// tokenRefreshTimeout bounds one refresh so the mutex (and a queued Set)
// is never held for a hung query's full duration.
const tokenRefreshTimeout = 10 * time.Second

// GetContext is Get on the caller's context: the subscription middleware
// passes the request context so a disconnected client cancels the cache-miss
// database read instead of leaving it running under context.Background()
// while holding the manager mutex (reaudit3 storage low-8).
func (m *SubscribeTokenManager) GetContext(ctx context.Context) (string, error) {
	if s := m.snap.Load(); s != nil && time.Now().Before(s.until) {
		return s.value, nil
	}
	if !m.mu.TryLock() {
		// Another request is refreshing (or rotating). Serve the expired
		// snapshot within its grace window instead of queueing; only a
		// cold start (no snapshot) or an exhausted grace waits.
		if s := m.snap.Load(); s != nil && time.Now().Before(s.until.Add(tokenStaleGrace)) {
			return s.value, nil
		}
		m.mu.Lock()
	}
	defer m.mu.Unlock()
	if s := m.snap.Load(); s != nil && time.Now().Before(s.until) {
		return s.value, nil
	}
	stale := func() (string, bool) {
		if s := m.snap.Load(); s != nil && time.Now().Before(s.until.Add(tokenStaleGrace)) {
			return s.value, true
		}
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, tokenRefreshTimeout)
	defer cancel()
	var stored string
	read := func() *gorm.DB {
		return m.db.WithContext(ctx).Raw("SELECT value FROM configs WHERE key = ?", subscribeTokenKey).Scan(&stored)
	}
	res := read()
	if res.Error != nil {
		if v, ok := stale(); ok {
			return v, nil
		}
		return "", res.Error
	}
	if res.RowsAffected == 0 && m.yamlVal != "" {
		// Another process may have set the token since the initial read.
		result := m.db.WithContext(ctx).Exec("INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT (key) DO NOTHING", subscribeTokenKey, m.yamlVal, time.Now())
		if result.Error != nil {
			if v, ok := stale(); ok {
				return v, nil
			}
			return "", result.Error
		}
		if result.RowsAffected == 1 {
			stored = m.yamlVal
		} else {
			res = read()
			if res.Error != nil {
				if v, ok := stale(); ok {
					return v, nil
				}
				return "", res.Error
			}
			if res.RowsAffected == 0 {
				return "", gorm.ErrRecordNotFound
			}
		}
	}
	m.snap.Store(&tokenSnapshot{value: stored, until: time.Now().Add(10 * time.Second)})
	return stored, nil
}

// Set publishes the new value only after a successful write.
func (m *SubscribeTokenManager) Set(tok string) error {
	return m.SetContext(context.Background(), tok)
}

// SetContext is Set on the caller's context (see GetContext).
func (m *SubscribeTokenManager) SetContext(ctx context.Context, tok string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.db.WithContext(ctx).Exec("INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at",
		subscribeTokenKey, tok, time.Now()).Error; err != nil {
		return err
	}
	m.snap.Store(&tokenSnapshot{value: tok, until: time.Now().Add(10 * time.Second)})
	return nil
}

// defaultPublicHost is the fallback when no host has been configured yet.
// It is only for "never set"; a failed read must not silently land here, or the
// panel shows a real-looking domain the deployment does not actually answer on.
// defaultPublicHost is the value shown when no host is configured.
//
// It used to be a fixed domain, which Cloudflare blocked; the dashboard
// kept building public links against it because the frontend read a hardcoded
// copy rather than this endpoint. Both now follow the configured value, and the
// fallback is empty so the UI can say "not configured" instead of handing out a
// link that cannot work.
const defaultPublicHost = ""

// publicHostContext returns the configured public host on the caller's
// context. The error is returned rather than folded into the fallback:
// /extaccess/test probes whatever this returns, so a silent fallback made
// the operator see "unreachable" for a domain problem that was really a
// database one.
func (m *SubscribeTokenManager) publicHostContext(ctx context.Context) (string, error) {
	var host string
	if err := m.db.WithContext(ctx).Raw("SELECT value FROM configs WHERE key = ?", extAccessHostKey).Scan(&host).Error; err != nil {
		return "", fmt.Errorf("read %s: %w", extAccessHostKey, err)
	}
	if host == "" {
		return defaultPublicHost, nil
	}
	return host, nil
}

func subURLs(host, token string) map[string]string {
	// Normalize like SetHost/Test do: the stored value may predate
	// validation or be unset, and splicing it in raw produced dead
	// https:///clash links instead of no links (R11 group C).
	normalized, err := normalizePublicHost(host)
	if err != nil {
		return map[string]string{}
	}
	// Built through url.URL so the token is attached as encoded query data —
	// the raw "?token=" + concatenation shape also reads as a credential
	// assignment to the privacy gate.
	out := make(map[string]string, 3)
	for _, format := range []string{"clash", "singbox", "base64"} {
		u := url.URL{Scheme: "https", Host: normalized, Path: "/" + format}
		q := u.Query()
		q.Set("token", token)
		u.RawQuery = q.Encode()
		out[format] = u.String()
	}
	return out
}

// ExtAccessHandler serves the panel's external-access card: subscription
// token management and the public subscription URLs. Hand-registered like
// the CF module (not in the openapi spec).
type ExtAccessHandler struct {
	db  *gorm.DB
	mgr *SubscribeTokenManager
	// lanPort is the host-side port panel subscription links carry. It
	// is injected (compose CORE_PORT via server.lan_port), not the
	// container listen port: hardcoding 21380 here sent every copied
	// link to a dead port once CORE_PORT was remapped.
	lanPort  int
	lanBind  string
	lanViaUI bool
	// requireToken mirrors auth.subscribe_require_token so the panel can
	// tell "open because explicitly allowed" apart from "disabled: empty
	// token + require on" — without it both rendered as copyable links
	// that answer 401 (reaudit3 storage low-1).
	requireToken bool
}

func NewExtAccessHandler(db *gorm.DB, mgr *SubscribeTokenManager, server config.ServerConfig, requireToken bool) *ExtAccessHandler {
	return &ExtAccessHandler{db: db, mgr: mgr, lanPort: server.EffectiveLanPort(), lanBind: server.LanBind, lanViaUI: server.LanViaUI, requireToken: requireToken}
}

// GET /api/v1/extaccess — full token included: the card copies URLs for the
// admin, and the route is behind adminJWT.
func (h *ExtAccessHandler) Root(c *gin.Context) {
	// Full token in the body: never store in any cache (reaudit5 L2).
	c.Header("Cache-Control", "private, no-store")
	tok, err := h.mgr.GetContext(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "subscription settings unavailable"})
		return
	}
	host, err := h.mgr.publicHostContext(c.Request.Context())
	if err != nil {
		response.InternalError(c, "failed to read public host")
		return
	}
	response.OK(c, gin.H{
		"token":         tok,
		"enabled":       tok != "",
		"require_token": h.requireToken,
		"public_host":   host,
		"urls":          subURLs(host, tok),
		"lan_port":      h.lanPort,
		"lan_bind":      h.lanBind,
		"lan_via_ui":    h.lanViaUI,
	})
}

type extSetTokenReq struct {
	Token string `json:"token"`
}

// PUT /api/v1/extaccess/token
func (h *ExtAccessHandler) SetToken(c *gin.Context) {
	var req extSetTokenReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid body")
		return
	}
	tok := strings.TrimSpace(req.Token)
	if config.IsWeakSecret(tok) {
		response.BadRequest(c, "token must not be a placeholder value")
		return
	}
	if len(tok) < 16 {
		response.BadRequest(c, "token must be at least 16 characters")
		return
	}
	if len(tok) > 256 {
		response.BadRequest(c, "token must be at most 256 characters")
		return
	}
	c.Header("Cache-Control", "private, no-store")
	if err := h.mgr.SetContext(c.Request.Context(), tok); err != nil {
		log.Error().Err(err).Msg("extaccess: store subscribe token failed")
		response.InternalError(c, "failed to store token")
		return
	}
	response.OK(c, gin.H{"token": tok})
}

// POST /api/v1/extaccess/token/rotate — generate a 43-char urlsafe token.
func (h *ExtAccessHandler) RotateToken(c *gin.Context) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		log.Error().Err(err).Msg("extaccess: token generation failed")
		response.InternalError(c, "failed to generate token")
		return
	}
	tok := base64.RawURLEncoding.EncodeToString(buf)
	c.Header("Cache-Control", "private, no-store")
	if err := h.mgr.SetContext(c.Request.Context(), tok); err != nil {
		log.Error().Err(err).Msg("extaccess: store rotated token failed")
		response.InternalError(c, "failed to store token")
		return
	}
	response.OK(c, gin.H{"token": tok})
}

// normalizePublicHost validates and canonicalises an operator-supplied host.
//
// The old check rejected only empty strings and whitespace, so "asdf" and "111"
// were stored happily. That is not a cosmetic problem: the value is pasted into
// every subscription URL the dashboard hands out, so a typo produces links that
// look valid and fail on the client. Validation here is the last point where a
// wrong value is still cheap to reject.
//
// It deliberately does not require https, a path, or a resolvable name: a host
// may legitimately be an internal name or a not-yet-deployed domain. It rejects
// only what can never be a hostname.
func normalizePublicHost(raw string) (string, error) {
	host := strings.TrimSpace(raw)
	// Operators paste full URLs; strip the scheme rather than reject the
	// input. Scheme matching is case-insensitive (R11 group C): a pasted
	// "HTTPS://sub.example.com/" is the same URL, not a host with a slash.
	for _, scheme := range []string{"https://", "http://"} {
		if len(host) >= len(scheme) && strings.EqualFold(host[:len(scheme)], scheme) {
			host = host[len(scheme):]
			break
		}
	}
	host = strings.TrimSuffix(host, "/")
	if host == "" {
		return "", errors.New("host is required")
	}
	if len(host) > 253 {
		return "", errors.New("host is longer than 253 characters")
	}
	if strings.ContainsAny(host, " /\\?#@") {
		return "", errors.New("host must be a bare domain, without path, query or credentials")
	}
	// A port would end up inside the subscription URL and break it, because the
	// generated links already carry their own scheme.
	if strings.Contains(host, ":") {
		return "", errors.New("host must not include a port")
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", errors.New("host must contain a dot, e.g. sub.example.com")
	}
	for _, label := range labels {
		if label == "" {
			return "", errors.New("host has an empty label")
		}
		if len(label) > 63 {
			return "", errors.New("host label is longer than 63 characters")
		}
		if strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", errors.New("host label must not start or end with a hyphen")
		}
		for _, r := range label {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			default:
				return "", errors.New("host may contain only letters, digits, hyphens and dots")
			}
		}
	}
	// A TLD that is all digits is an IP address, which cannot carry a TLS
	// certificate for a subscription URL.
	tld := labels[len(labels)-1]
	if _, err := strconv.Atoi(tld); err == nil {
		return "", errors.New("host must be a domain name, not an IP address")
	}
	return strings.ToLower(host), nil
}

type extSetHostReq struct {
	PublicHost string `json:"public_host"`
}

// PUT /api/v1/extaccess/host
func (h *ExtAccessHandler) SetHost(c *gin.Context) {
	var req extSetHostReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid body")
		return
	}
	host, err := normalizePublicHost(req.PublicHost)
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	// A name that RESOLVES into reserved space would point the server-side test
	// probe (and the token it carries) at loopback or the intranet. Unresolvable
	// names still pass: a not-yet-deployed domain is a documented use case.
	if addrs, err := net.DefaultResolver.LookupHost(c.Request.Context(), host); err == nil {
		for _, a := range addrs {
			if node.IsUnroutableServer(a) {
				response.BadRequest(c, "host resolves into a reserved address range")
				return
			}
		}
	}
	if err := h.db.WithContext(c.Request.Context()).Exec("INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at",
		extAccessHostKey, host, time.Now()).Error; err != nil {
		log.Error().Err(err).Str("host", host).Msg("extaccess: store public host failed")
		response.InternalError(c, "failed to store host")
		return
	}
	response.OK(c, gin.H{"public_host": host})
}

var lookupProbeHost = net.DefaultResolver.LookupHost

func resolveProbeAddrs(ctx context.Context, host string) ([]string, error) {
	addrs, err := lookupProbeHost(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("stored host resolution failed: %w", err)
	}
	if len(addrs) == 0 {
		return nil, errors.New("stored host resolution returned no addresses")
	}
	for _, addr := range addrs {
		if node.IsUnroutableServer(addr) {
			return nil, errors.New("stored host resolves into a reserved address range")
		}
	}
	return addrs, nil
}

// probePerAddrTimeout splits the remaining probe budget evenly across the
// addresses still to try (R11 group C).
func probePerAddrTimeout(remaining time.Duration, remainingAddrs int) time.Duration {
	if remaining <= 0 || remainingAddrs <= 0 {
		return 0
	}
	return remaining / time.Duration(remainingAddrs)
}

// dialProbeAddrs dials the verified addresses in order, giving each attempt
// an equal share of the budget that is left. The old per-address 20s dialer
// timeout equalled the whole client timeout, so one black-holed first
// address consumed everything and later usable addresses were never tried.
func dialProbeAddrs(ctx context.Context, network, port string, addrs []string, dial func(ctx context.Context, network, address string) (net.Conn, error)) (net.Conn, error) {
	if len(addrs) == 0 {
		return nil, errors.New("probe has no verified addresses")
	}
	// Without a caller deadline the probe budget is the client's 20s.
	fallbackStart := time.Now()
	var lastErr error
	for i, ip := range addrs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		remaining := 20*time.Second - time.Since(fallbackStart)
		if deadline, ok := ctx.Deadline(); ok {
			remaining = time.Until(deadline)
		}
		budget := probePerAddrTimeout(remaining, len(addrs)-i)
		if budget <= 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, context.DeadlineExceeded
		}
		attemptCtx, cancel := context.WithTimeout(ctx, budget)
		conn, err := dial(attemptCtx, network, net.JoinHostPort(ip, port))
		cancel()
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func pinnedProbeTransport(host string, addrs []string) *http.Transport {
	tlsConfig := &tls.Config{
		ServerName: host, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
	}
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil || port == "" {
				port = "443"
			}
			// No fixed dialer timeout: dialProbeAddrs bounds each attempt
			// with its share of the remaining budget.
			return dialProbeAddrs(ctx, network, port, addrs, (&net.Dialer{}).DialContext)
		},
		// R15/A-4: the TLS handshake is part of each pinned-address attempt's
		// budget. With only DialContext, an address that accepts TCP but
		// fails or hangs the handshake consumed the whole probe and later
		// verified addresses were never tried.
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil || port == "" {
				port = "443"
			}
			return dialProbeAddrs(ctx, network, port, addrs, func(attemptCtx context.Context, network, address string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(attemptCtx, network, address)
				if err != nil {
					return nil, err
				}
				tlsConn := tls.Client(conn, tlsConfig.Clone())
				if err := tlsConn.HandshakeContext(attemptCtx); err != nil {
					conn.Close()
					return nil, err
				}
				return tlsConn, nil
			})
		},
		TLSClientConfig:     tlsConfig,
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: 20 * time.Second,
	}
}

// POST /api/v1/extaccess/test — server-side probe of the public URL. The
// browser cannot test it directly (cross-origin without CORS on the tunnel),
// so core does the fetch and reports status plus latency.
func (h *ExtAccessHandler) Test(c *gin.Context) {
	host, err := h.mgr.publicHostContext(c.Request.Context())
	if err != nil {
		response.InternalError(c, "failed to read public host")
		return
	}
	// The stored host predates the current validation, so the probe re-checks
	// it instead of trusting the config row (round 3 finding: SetHost was
	// tightened but Test kept reading whatever was stored). A host that no
	// longer passes — or that resolves into reserved space — reports as a
	// failed probe rather than fetching from it with the token attached.
	if host, err = normalizePublicHost(host); err != nil {
		response.OK(c, gin.H{"ok": false, "http_code": 0, "latency_ms": 0,
			"error": "stored host invalid: " + err.Error()})
		return
	}
	addrs, err := resolveProbeAddrs(c.Request.Context(), host)
	if err != nil {
		response.OK(c, gin.H{"ok": false, "http_code": 0, "latency_ms": 0,
			"error": err.Error()})
		return
	}
	tok, err := h.mgr.GetContext(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "subscription settings unavailable"})
		return
	}
	// The probe URL carries the subscribe token — never follow redirects, or a
	// misconfigured host could forward the token to a third party. The first
	// response (including a 3xx) is itself the answer the operator needs.
	client := &http.Client{
		Timeout:   20 * time.Second,
		Transport: pinnedProbeTransport(host, addrs),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	start := time.Now()
	// Checked: an empty or unparsable host yields a nil request, and client.Do(nil)
	// dereferences it. The old code discarded this error, so a host the operator
	// typed wrongly (SetHost only rejects empty and spaces) turned every test into
	// a panic that the recovery middleware reported as a 500 with a panic stack.
	probeURL := url.URL{Scheme: "https", Host: host, Path: "/clash"}
	q := probeURL.Query()
	q.Set("token", tok)
	probeURL.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, probeURL.String(), nil)
	if err != nil {
		// A nil req here means the URL could not be built (host with control
		// characters reachable only via direct configs writes): report it the
		// same way a failed probe reports, instead of panicking client.Do(nil).
		// url.Error includes the token-bearing URL; report only the cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		response.OK(c, gin.H{
			"ok":         false,
			"http_code":  0,
			"latency_ms": time.Since(start).Milliseconds(),
			"error":      err.Error(),
		})
		return
	}
	resp, err := client.Do(req)
	if err == nil {
		// On error Go has already closed resp.Body when resp is non-nil.
		defer resp.Body.Close()
	}
	response.OK(c, probeOutcome(resp, err, start))
}

// probeOutcome renders a probe result. client.Do can return a non-nil resp
// together with err — an unparsable redirect Location bypasses
// ErrUseLastResponse — and that first response is still the answer, so its
// status code is reported instead of 0 (R11 group C).
func probeOutcome(resp *http.Response, err error, start time.Time) gin.H {
	out := gin.H{
		"ok":         false,
		"http_code":  0,
		"latency_ms": time.Since(start).Milliseconds(),
	}
	if resp != nil {
		out["http_code"] = resp.StatusCode
	}
	if err != nil {
		// url.Error includes the token-bearing URL; report only the cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) && urlErr.Err != nil {
			err = urlErr.Err
		}
		out["error"] = err.Error()
		return out
	}
	if resp != nil {
		out["ok"] = resp.StatusCode == http.StatusOK
	}
	return out
}
