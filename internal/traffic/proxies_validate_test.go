package traffic

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchProxiesRejectsMissingProxiesField(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	r := &Reporter{mihomoURL: srv.URL, httpClient: srv.Client()}
	if _, err := r.fetchProxies(context.Background()); err == nil {
		t.Fatal("a 200 with no proxies field must be an error, not zero traffic")
	}
}

func TestFetchProxiesRejectsOversizedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("x", mihomoProxiesMaxBody+10)))
	}))
	defer srv.Close()
	r := &Reporter{mihomoURL: srv.URL, httpClient: srv.Client()}
	if _, err := r.fetchProxies(context.Background()); err == nil {
		t.Fatal("an oversized /proxies body must be refused")
	}
}
