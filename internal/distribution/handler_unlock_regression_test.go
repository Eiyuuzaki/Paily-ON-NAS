package distribution

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/gin-gonic/gin"
)

func mf5UnlockRequest(h *Handler, value string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/links", nil)
	h.Distribute(c, api.DistributeParamsFormat("links"), api.DistributeParams{
		FilterUnlock: &value,
	})
	return w
}

func TestMF5FilterUnlockInputLimits(t *testing.T) {
	distinct := make([]string, 65)
	for i := range distinct {
		distinct[i] = fmt.Sprintf("service-%02d", i)
	}
	repeated := make([]string, 100)
	for i := range repeated {
		repeated[i] = "netflix"
	}

	tests := []struct {
		name       string
		value      string
		wantStatus int
		wantError  string
	}{
		{
			name:       "more than 4096 bytes",
			value:      strings.Repeat("x", 4097),
			wantStatus: http.StatusBadRequest,
			wantError:  "filter_unlock exceeds 4096 bytes",
		},
		{
			name:       "65 distinct nonempty values",
			value:      strings.Join(distinct, "|"),
			wantStatus: http.StatusBadRequest,
			wantError:  "filter_unlock exceeds 64 values",
		},
		{
			name:       "100 repetitions count as one value",
			value:      strings.Join(repeated, "|"),
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := bucketEntry(t, "HK-01", "93.184.216.81", false, 0.95)
			entry.StreamingResult = map[string]bool{
				"netflix": true,
				"disney":  true,
			}
			h, fake := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{entry})

			w := mf5UnlockRequest(h, tt.value)
			if w.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s",
					w.Code, tt.wantStatus, w.Body.String())
			}
			if tt.wantError != "" && !strings.Contains(w.Body.String(), tt.wantError) {
				t.Fatalf("body = %s, want error %q", w.Body.String(), tt.wantError)
			}
			if tt.wantStatus == http.StatusOK {
				if w.Body.Len() == 0 {
					t.Fatal("accepted filter produced an empty response")
				}
				if len(fake.served) != 1 {
					t.Fatalf("served set = %v, want the matching node", fake.served)
				}
				if _, ok := fake.served[entry.ID]; !ok {
					t.Fatalf("served set does not contain matching node %s", entry.ID)
				}
			}
		})
	}
}

func TestMF5FilterUnlockMultipleValuesDefaultToIntersection(t *testing.T) {
	both := bucketEntry(t, "HK-01", "93.184.216.91", false, 0.95)
	both.StreamingResult = map[string]bool{
		"netflix": true,
		"disney":  true,
	}
	netflixOnly := bucketEntry(t, "HK-02", "93.184.216.92", false, 0.95)
	netflixOnly.StreamingResult = map[string]bool{
		"netflix": true,
		"disney":  false,
	}
	disneyOnly := bucketEntry(t, "HK-03", "93.184.216.93", false, 0.95)
	disneyOnly.StreamingResult = map[string]bool{
		"netflix": false,
		"disney":  true,
	}
	neither := bucketEntry(t, "HK-04", "93.184.216.94", false, 0.95)
	neither.StreamingResult = map[string]bool{
		"netflix": false,
		"disney":  false,
	}

	h, fake := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{
		both,
		netflixOnly,
		disneyOnly,
		neither,
	})
	w := mf5UnlockRequest(h, "netflix|disney")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", w.Code, w.Body.String())
	}
	if len(fake.served) != 1 {
		t.Fatalf("served set = %v, want only the node unlocking both services", fake.served)
	}
	if _, ok := fake.served[both.ID]; !ok {
		t.Fatalf("served set does not contain the node unlocking both services: %v",
			fake.served)
	}
}

func TestMF5UnlockMatchingPreservesSelectAndMarkSemantics(t *testing.T) {
	tests := []struct {
		name       string
		streaming  map[string]bool
		wantSelect bool
		wantMark   bool
	}{
		{
			name:       "no results",
			wantSelect: false,
			wantMark:   false,
		},
		{
			name: "both unlocked",
			streaming: map[string]bool{
				"netflix": true,
				"disney":  true,
			},
			wantSelect: true,
			wantMark:   true,
		},
		{
			name: "netflix only",
			streaming: map[string]bool{
				"netflix": true,
				"disney":  false,
			},
			wantSelect: false,
			wantMark:   true,
		},
		{
			name: "disney only",
			streaming: map[string]bool{
				"netflix": false,
				"disney":  true,
			},
			wantSelect: false,
			wantMark:   true,
		},
		{
			name: "neither unlocked",
			streaming: map[string]bool{
				"netflix": false,
				"disney":  false,
			},
			wantSelect: false,
			wantMark:   false,
		},
		{
			name: "case insensitive service names",
			streaming: map[string]bool{
				"Netflix": true,
				"DISNEY":  true,
			},
			wantSelect: true,
			wantMark:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := &cache.NodeCacheEntry{StreamingResult: tt.streaming}
			requested := []string{"netflix", "disney"}

			if got := nodeMatchesUnlocks(entry, requested); got != tt.wantSelect {
				t.Errorf("select match = %v, want %v", got, tt.wantSelect)
			}
			if got := nodeMatchesAnyUnlock(entry, requested); got != tt.wantMark {
				t.Errorf("mark match = %v, want %v", got, tt.wantMark)
			}
		})
	}
}
