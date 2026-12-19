package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/gin-gonic/gin"
)

func checkerAuthEngine(cfg *config.Config) (*gin.Engine, *string) {
	gin.SetMode(gin.TestMode)
	got := new(string)
	r := gin.New()
	r.Use(CheckerTagMiddleware(cfg))
	r.GET("/probe", func(c *gin.Context) {
		*got = CheckerTagFromCtx(c)
		c.Status(http.StatusOK)
	})
	return r, got
}

func probeStatus(r *gin.Engine, auth string) int {
	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code
}

func TestCheckerAuthAcceptsCaseInsensitiveBearer(t *testing.T) {
	cfg := &config.Config{Checkers: []config.CheckerEntry{{Tag: "nas", Secret: "s3cret-nas"}}}
	r, got := checkerAuthEngine(cfg)
	for _, auth := range []string{"Bearer s3cret-nas", "bearer s3cret-nas", "BEARER s3cret-nas", "Bearer  s3cret-nas"} {
		if code := probeStatus(r, auth); code != http.StatusOK {
			t.Fatalf("%q: status %d, want 200", auth, code)
		}
		if *got != "nas" {
			t.Fatalf("%q: tag %q, want nas", auth, *got)
		}
	}
	if code := probeStatus(r, "Bearer wrong"); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: status %d, want 401", code)
	}
	if code := probeStatus(r, "s3cret-nas"); code != http.StatusUnauthorized {
		t.Fatalf("missing scheme: status %d, want 401", code)
	}
}

// Audit 7-11: a secret shared by two checkers must not attribute submissions
// to the first entry; it is rejected until the config is fixed.
func TestCheckerAuthRejectsDuplicatedSecret(t *testing.T) {
	cfg := &config.Config{Checkers: []config.CheckerEntry{
		{Tag: "one", Secret: "shared-secret"},
		{Tag: "two", Secret: "shared-secret"},
		{Tag: "solo", Secret: "solo-secret"},
	}}
	r, got := checkerAuthEngine(cfg)
	if code := probeStatus(r, "Bearer shared-secret"); code != http.StatusUnauthorized {
		t.Fatalf("duplicated secret: status %d, want 401", code)
	}
	if code := probeStatus(r, "Bearer solo-secret"); code != http.StatusOK || *got != "solo" {
		t.Fatalf("unique secret: status %d tag %q, want 200/solo", code, *got)
	}
}

func TestCheckerAuthServiceSecretFallback(t *testing.T) {
	cfg := &config.Config{}
	cfg.Auth.ServiceSecret = "service-secret"
	r, got := checkerAuthEngine(cfg)
	if code := probeStatus(r, "Bearer service-secret"); code != http.StatusOK || *got != "default" {
		t.Fatalf("service secret: status %d tag %q, want 200/default", code, *got)
	}

	// A service secret that duplicates a checker secret is ambiguous and
	// rejected rather than attributed to either identity.
	cfg2 := &config.Config{Checkers: []config.CheckerEntry{{Tag: "nas", Secret: "same-secret"}}}
	cfg2.Auth.ServiceSecret = "same-secret"
	r2, _ := checkerAuthEngine(cfg2)
	if code := probeStatus(r2, "Bearer same-secret"); code != http.StatusUnauthorized {
		t.Fatalf("clashing service secret: status %d, want 401", code)
	}
}

// Audit 7-12: a panic after the response was written must not append an
// error body; a panic before any write still yields the 500 JSON.
func TestRecoveryRespectsWrittenResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Recovery())
	r.GET("/written", func(c *gin.Context) {
		c.String(http.StatusOK, "partial")
		panic("boom")
	})
	r.GET("/clean", func(c *gin.Context) {
		panic("boom")
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/written", nil))
	if w.Code != http.StatusOK || w.Body.String() != "partial" {
		t.Fatalf("written response: status %d body %q, want 200/partial", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/clean", nil))
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "internal server error") {
		t.Fatalf("clean panic: status %d body %q, want 500 JSON", w.Code, w.Body.String())
	}
}
