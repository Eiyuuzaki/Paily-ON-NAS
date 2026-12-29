package distribution

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	_ "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/base64"
	_ "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/clash"
	_ "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/singbox"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type fakeDistributionCache struct {
	entries     []*cache.NodeCacheEntry
	served      map[uuid.UUID]struct{}
	generations int
}

func (f *fakeDistributionCache) Ready() bool { return true }

func (f *fakeDistributionCache) Readiness() (cache.Readiness, time.Duration) {
	return cache.ReadinessReady, 0
}

func (f *fakeDistributionCache) Size() int { return len(f.entries) }

func (f *fakeDistributionCache) ForTag(_ string) []*cache.NodeCacheEntry {
	return f.entries
}

func (f *fakeDistributionCache) RecordDistributionSelection(ids map[uuid.UUID]struct{}) {
	f.served = make(map[uuid.UUID]struct{}, len(ids))
	for id := range ids {
		f.served[id] = struct{}{}
	}
}

func (f *fakeDistributionCache) RecordGeneration(_ string, _ int) {
	f.generations++
}

func newDistributionE2EHandler(t *testing.T, entries []*cache.NodeCacheEntry) (*Handler, *fakeDistributionCache) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Config{}, &model.FormatConfig{}, &model.Source{}, &model.NodeTimeHealth{}, &model.WorkerHealth{}); err != nil {
		t.Fatal(err)
	}

	for _, entry := range entries {
		entry.ID = uuid.New()
		entry.Alive = true
	}
	fake := &fakeDistributionCache{entries: entries}
	h := &Handler{
		cache:     fake,
		db:        db,
		cfg:       &config.Config{},
		cfgValues: map[string]string{},
		cfgExpire: time.Now().Add(time.Minute),
	}
	h.cfgSel = buildSelectionConfig(h.cfgValues)
	return h, fake
}

func distributeE2ERequest(h *Handler, formatName string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/"+formatName, nil)
	h.Distribute(c, api.DistributeParamsFormat(formatName), api.DistributeParams{})
	return w
}

func TestSubscriptionRequiresFirstSnapshot(t *testing.T) {
	h, _ := newDistributionE2EHandler(t, nil)
	cacheBeforeSwap := &cache.AliveCache{}
	h.cache = cacheBeforeSwap
	for _, name := range []string{"clash", "singbox", "base64", "links"} {
		w := distributeE2ERequest(h, name)
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
			t.Errorf("%s before first snapshot: status=%d", name, w.Code)
		}
	}
	if len(cacheBeforeSwap.Status().Subscriptions) != 0 {
		t.Fatal("a failed refresh published a generation")
	}
}

func TestUpdateIntervalWithoutMeteredSources(t *testing.T) {
	h, _ := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{bucketEntry(t, "test", "8.8.4.4", false, 0.96)})
	h.cfgValues["dist_profile_update_interval"] = "6"
	for _, name := range []string{"clash", "singbox", "base64"} {
		w := distributeE2ERequest(h, name)
		if w.Code != http.StatusOK || w.Header().Get("Profile-Update-Interval") != "6" ||
			w.Header().Get("Subscription-Userinfo") != "" {
			t.Errorf("%s: status=%d, update interval should be independent of usage", name, w.Code)
		}
	}
}

func TestDistributePublishesEmittedSelection(t *testing.T) {
	for _, formatName := range []string{"links", "base64"} {
		t.Run(formatName, func(t *testing.T) {
			entries := []*cache.NodeCacheEntry{
				bucketEntry(t, "HK-01", "93.184.216.11", false, 0.95),
				bucketEntry(t, "HK-02", "93.184.216.12", false, 0.95),
			}
			h, fake := newDistributionE2EHandler(t, entries)
			w := distributeE2ERequest(h, formatName)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
			}
			if w.Body.Len() == 0 {
				t.Fatal("empty subscription response")
			}
			if len(fake.served) != len(entries) {
				t.Fatalf("served set = %v, want %d entries", fake.served, len(entries))
			}
			for _, entry := range entries {
				if _, ok := fake.served[entry.ID]; !ok {
					t.Errorf("served set does not contain emitted node %s", entry.ID)
				}
			}
		})
	}
}

func TestDistributePublishesVariantOnlySelection(t *testing.T) {
	// The fractional port rejects the main outbound; the integer CF variant
	// must still publish this node as served.
	n, err := node.New(map[string]any{
		"name":       "CF-HK-01",
		"type":       "vmess",
		"server":     "93.184.216.55",
		"port":       float64(443.5),
		"uuid":       "00000000-0000-0000-0000-000000000001",
		"tls":        true,
		"servername": "dcf1.example.workers.dev",
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(n.ClashMap())
	if err != nil {
		t.Fatal(err)
	}
	entry := bucketEntry(t, "CF-HK-01", "93.184.216.55", false, 0.95)
	entry.ProxyNode = n
	entry.Raw = string(raw)
	h, fake := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{entry})
	w := distributeE2ERequest(h, "singbox")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var output struct {
		Outbounds []struct {
			ServerPort int `json:"server_port"`
		} `json:"outbounds"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &output); err != nil {
		t.Fatalf("invalid singbox response: %v; body = %s", err, w.Body.String())
	}
	variantEmitted := false
	for _, outbound := range output.Outbounds {
		if outbound.ServerPort == 8443 {
			variantEmitted = true
		}
	}
	if !variantEmitted {
		t.Fatalf("missing accepted port variant: %s", w.Body.String())
	}
	if _, ok := fake.served[entry.ID]; !ok {
		t.Fatalf("served set %v does not contain variant-only node %s", fake.served, entry.ID)
	}
}
