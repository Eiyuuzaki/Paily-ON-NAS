package checker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"
)

func TestGeoIPBatchURLUsesHTTP(t *testing.T) {
	u, err := url.Parse(geoIPBatchURL)
	if err != nil {
		t.Fatalf("parse GeoIP batch URL: %v", err)
	}
	if u.Scheme != "http" {
		t.Fatalf("GeoIP batch URL scheme = %q, want %q", u.Scheme, "http")
	}
}

func TestEnrichRegionFromEgressSkipsNonOKBatch(t *testing.T) {
	var requestCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++

		var batch []string
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Errorf("decode batch request: %v", err)
			return
		}

		if requestCount == 1 {
			http.Error(w, "SSL unavailable", http.StatusForbidden)
			return
		}

		if len(batch) == 0 {
			t.Error("second batch is empty")
			return
		}
		_ = json.NewEncoder(w).Encode([]geoipEntry{
			{
				Query:       batch[0],
				CountryCode: "US",
			},
		})
	}))
	defer server.Close()

	oldURL := geoIPBatchURL
	geoIPBatchURL = server.URL + "/batch?fields=query,countryCode"
	t.Cleanup(func() {
		geoIPBatchURL = oldURL
	})

	egressIPs := make(map[uuid.UUID]string, 101)
	for i := 1; i <= 101; i++ {
		egressIPs[uuid.New()] = fmt.Sprintf("203.0.113.%d", i)
	}
	regionUpdates := make(map[uuid.UUID]string)
	regionSources := make(map[uuid.UUID]string)

	enrichRegionFromEgress(context.Background(), egressIPs, regionUpdates, regionSources)

	if requestCount != 2 {
		t.Fatalf("request count = %d, want 2 after skipping the 403 batch", requestCount)
	}
	if len(regionUpdates) != 1 {
		t.Fatalf("updated region count = %d, want 1", len(regionUpdates))
	}
	for id, region := range regionUpdates {
		if region != "US" {
			t.Fatalf("region for node %s = %q, want %q", id, region, "US")
		}
		if regionSources[id] != "native_egress" {
			t.Fatalf("region source for node %s = %q, want %q", id, regionSources[id], "native_egress")
		}
	}
}
