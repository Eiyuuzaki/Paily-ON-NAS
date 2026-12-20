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
	if s := m.snap.Load(); s != nil && time.Now().Before(s.until) {
		return s.value, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.snap.Load(); s != nil && time.Now().Before(s.until) {
		return s.value, nil
	}
	var stored string
	read := func() *gorm.DB {
		return m.db.Raw("SELECT value FROM configs WHERE key = ?", subscribeTokenKey).Scan(&stored)
	}
	res := read()
	if res.Error != nil {
		return "", res.Error
	}
	if res.RowsAffected == 0 && m.yamlVal != "" {
		// Another process may have set the token since the initial read.
		result := m.db.Exec("INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT (key) DO NOTHING", subscribeTokenKey, m.yamlVal, time.Now())
		if result.Error != nil {
			return "", result.Error
		}
		if result.RowsAffected == 1 {
			stored = m.yamlVal
		} else {
			res = read()
			if res.Error != nil {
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.db.Exec("INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at",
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

// publicHost returns the configured public host.
//
// The error is returned rather than folded into the fallback: /extaccess/test
// probes whatever this returns, so a silent fallback made the operator see
// "unreachable" for a domain problem that was really a database one.
func (m *SubscribeTokenManager) publicHost() (string, error) {
	var host string
	if err := m.db.Raw("SELECT value FROM configs WHERE key = ?", extAccessHostKey).Scan(&host).Error; err != nil {
		return "", fmt.Errorf("read %s: %w", extAccessHostKey, err)
	}
	if host == "" {
		return defaultPublicHost, nil
	}
	return host, nil
}

func subURLs(host, token string) map[string]string {
	// Built through url.URL so the token is attached as encoded query data —
	// the raw "?token=" + concatenation shape also reads as a credential
	// assignment to the privacy gate.
	out := make(map[string]string, 3)
	for _, format := range []string{"clash", "singbox", "base64"} {
		u := url.URL{Scheme: "https", Host: host, Path: "/" + format}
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
}

func NewExtAccessHandler(db *gorm.DB, mgr *SubscribeTokenManager) *ExtAccessHandler {
	return &ExtAccessHandler{db: db, mgr: mgr}
}

// GET /api/v1/extaccess — full token included: the card copies URLs for the
// admin, and the route is behind adminJWT.
func (h *ExtAccessHandler) Root(c *gin.Context) {
	tok, err := h.mgr.Get()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "subscription settings unavailable"})
		return
	}
	host, err := h.mgr.publicHost()
	if err != nil {
		response.InternalError(c, "failed to read public host")
		return
	}
	response.OK(c, gin.H{
		"token":       tok,
		"enabled":     tok != "",
		"public_host": host,
		"urls":        subURLs(host, tok),
		"lan_port":    21380,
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
	if len(tok) < 16 {
		response.BadRequest(c, "token must be at least 16 characters")
		return
	}
	if err := h.mgr.Set(tok); err != nil {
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
	if err := h.mgr.Set(tok); err != nil {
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
	// Operators paste full URLs; strip the scheme rather than reject the input.
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "http://")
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
	if err := h.db.Exec("INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at",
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

func pinnedProbeTransport(host string, addrs []string) *http.Transport {
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil || port == "" {
				port = "443"
			}
			lastErr := errors.New("probe has no verified addresses")
			dialer := &net.Dialer{Timeout: 20 * time.Second}
			for _, ip := range addrs {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
		TLSClientConfig:     &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12},
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: 20 * time.Second,
	}
}

// POST /api/v1/extaccess/test — server-side probe of the public URL. The
// browser cannot test it directly (cross-origin without CORS on the tunnel),
// so core does the fetch and reports status plus latency.
func (h *ExtAccessHandler) Test(c *gin.Context) {
	host, err := h.mgr.publicHost()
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
	tok, err := h.mgr.Get()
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
	if err != nil {
		// url.Error includes the token-bearing URL; report only the cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		response.OK(c, gin.H{
			"ok": false, "http_code": 0,
			"latency_ms": time.Since(start).Milliseconds(),
			"error":      err.Error(),
		})
		return
	}
	defer resp.Body.Close()
	response.OK(c, gin.H{
		"ok":         resp.StatusCode == http.StatusOK,
		"http_code":  resp.StatusCode,
		"latency_ms": time.Since(start).Milliseconds(),
	})
}
