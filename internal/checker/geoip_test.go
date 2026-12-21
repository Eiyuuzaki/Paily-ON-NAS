package checker

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func useGeoIPTestServer(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	old := geoIPLookupBaseURL
	geoIPLookupBaseURL = server.URL
	t.Cleanup(func() { geoIPLookupBaseURL = old })
}

func TestGeoIPLookupUsesHTTPS(t *testing.T) {
	u, err := url.Parse(geoIPLookupBaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" {
		t.Fatalf("GeoIP scheme = %q, want https", u.Scheme)
	}
}

func TestEnrichRegionFromEgressNormalizesCountry(t *testing.T) {
	for _, tt := range []struct {
		name string
		code string
		want string
	}{
		{"lowercase", "cn", "CN"},
		{"padded", " cn ", "CN"},
		{"alpha3", " usa ", "US"}, // F1-21: alpha-3 maps to alpha-2
		{"invalid", " xxx ", ""},
		{"uppercase", "HK", "HK"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			useGeoIPTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/8.8.8.8" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				fmt.Fprintf(w, `{"ip":"8.8.8.8","location":{"country_code":%q}}`, tt.code)
			})
			id := uuid.New()
			regions := make(map[uuid.UUID]string)
			sources := make(map[uuid.UUID]string)
			enrichRegionFromEgress(context.Background(), map[uuid.UUID]string{id: "8.8.8.8"}, regions, sources)
			if tt.want == "" {
				if len(regions) != 0 || len(sources) != 0 {
					t.Fatalf("invalid country wrote regions=%v sources=%v", regions, sources)
				}
				return
			}
			if regions[id] != tt.want || sources[id] != "native_egress" {
				t.Fatalf("region/source = %q/%q, want %q/native_egress", regions[id], sources[id], tt.want)
			}
		})
	}
}

func TestEnrichRegionFromEgressSkipsFailedLookups(t *testing.T) {
	t.Run("500", func(t *testing.T) {
		useGeoIPTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/1.1.1.1":
				http.Error(w, "unavailable", http.StatusInternalServerError)
			case "/8.8.8.8":
				fmt.Fprint(w, `{"ip":"8.8.8.8","location":{"country_code":"US"}}`)
			default:
				t.Errorf("unexpected path: %s", r.URL.Path)
				http.NotFound(w, r)
			}
		})
		bad, good, shared := uuid.New(), uuid.New(), uuid.New()
		regions := make(map[uuid.UUID]string)
		sources := make(map[uuid.UUID]string)
		enrichRegionFromEgress(context.Background(), map[uuid.UUID]string{
			bad:    "1.1.1.1",
			good:   "8.8.8.8",
			shared: "8.8.8.8",
		}, regions, sources)
		if len(regions) != 2 || len(sources) != 2 {
			t.Fatalf("regions=%v sources=%v, want only the two successful-IP nodes", regions, sources)
		}
		for _, id := range []uuid.UUID{good, shared} {
			if regions[id] != "US" || sources[id] != "native_egress" {
				t.Fatalf("node %s: region/source = %q/%q", id, regions[id], sources[id])
			}
		}
	})

	t.Run("429", func(t *testing.T) {
		var requests int32
		useGeoIPTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&requests, 1)
			http.Error(w, "rate limited", http.StatusTooManyRequests)
		})
		ips := make(map[uuid.UUID]string, 20)
		for i := 1; i <= 20; i++ {
			ips[uuid.New()] = fmt.Sprintf("192.0.2.%d", i)
		}
		regions := make(map[uuid.UUID]string)
		sources := make(map[uuid.UUID]string)
		enrichRegionFromEgress(context.Background(), ips, regions, sources)
		if len(regions) != 0 || len(sources) != 0 {
			t.Fatalf("rate-limited lookups wrote regions=%v sources=%v", regions, sources)
		}
		if got := atomic.LoadInt32(&requests); got == 0 || got > 8 {
			t.Fatalf("request count = %d, want 1..8 with no further waves", got)
		}
	})
}

func TestLookupGeoIPCountriesRejectsMismatchedIP(t *testing.T) {
	useGeoIPTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ip":"9.9.9.9","location":{"country_code":"US"}}`)
	})
	got := lookupGeoIPCountries(context.Background(), []string{"8.8.8.8"})
	if len(got) != 0 {
		t.Fatalf("mismatched response accepted: %v", got)
	}
}

func TestLookupGeoIPCountriesDeduplicatesAndSkipsInvalidIPs(t *testing.T) {
	var requests int32
	useGeoIPTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		fmt.Fprint(w, `{"location":{"country_code":" us "}}`)
	})
	got := lookupGeoIPCountries(context.Background(), []string{"8.8.8.8", "8.8.8.8", "", "not-an-ip"})
	if len(got) != 1 || got["8.8.8.8"] != "US" {
		t.Fatalf("countries = %v, want only 8.8.8.8:US", got)
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("request count = %d, want 1", got)
	}
}

// The per-call sub-budget bounds a slow endpoint: with a short timeout the
// lookup returns promptly with whatever partial results it gathered instead
// of consuming the checker round.
func TestLookupGeoIPCountriesSubBudget(t *testing.T) {
	useGeoIPTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/1.1.1.1" {
			fmt.Fprint(w, `{"ip":"1.1.1.1","location":{"country_code":"AU"}}`)
			return
		}
		<-r.Context().Done()
	})
	old := geoIPLookupTimeout
	geoIPLookupTimeout = 300 * time.Millisecond
	t.Cleanup(func() { geoIPLookupTimeout = old })

	start := time.Now()
	got := lookupGeoIPCountries(context.Background(), []string{"1.1.1.1", "2.2.2.2"})
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("lookup took %v, sub-budget not enforced", elapsed)
	}
	if got["1.1.1.1"] != "AU" {
		t.Fatalf("partial result lost: %v", got)
	}
	if _, ok := got["2.2.2.2"]; ok {
		t.Fatalf("timed-out lookup recorded a country: %v", got)
	}
}
