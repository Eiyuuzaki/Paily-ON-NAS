package handler

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R11 B-7: a node's newest deep check carrying an empty, null or
// non-string path_key must not shadow its older valid observation.
// The non-empty-string condition lives in the ranked CTE, before
// ROW_NUMBER picks the latest row per node.
func TestPathQualityEmptyPathKeyDoesNotShadowOlderObservation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "path-quality.sqlite")
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.NodeDeepCheck{}, &model.NodeInitialCheck{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	now := time.Now().UTC()
	seed := func(checks ...struct {
		age      time.Duration
		metadata string
	},
	) {
		id := uuid.New()
		node := model.Node{
			ID: id, Hash: id.String(), Server: id.String() + ".example",
			Protocol: "vless", Raw: "{}", Alive: true,
		}
		if err := db.Create(&node).Error; err != nil {
			t.Fatalf("seed node: %v", err)
		}
		for _, c := range checks {
			dc := model.NodeDeepCheck{
				NodeID: id, Source: "direct", Metadata: c.metadata,
				AvgLatencyMs: 100, JitterMs: 5, CheckedAt: now.Add(c.age),
			}
			if err := db.Create(&dc).Error; err != nil {
				t.Fatalf("seed deep check: %v", err)
			}
		}
	}
	type check = struct {
		age      time.Duration
		metadata string
	}
	// Valid older observation, empty-string latest.
	seed(
		check{-2 * time.Hour, `{"path_key":"path-a"}`},
		check{-time.Hour, `{"path_key":""}`},
	)
	// Valid older observation, JSON-null latest.
	seed(
		check{-2 * time.Hour, `{"path_key":"path-b"}`},
		check{-time.Hour, `{"path_key":null}`},
	)
	// Valid older observation, non-string latest.
	seed(
		check{-2 * time.Hour, `{"path_key":"path-c"}`},
		check{-time.Hour, `{"path_key":42}`},
	)
	// Only an empty path_key: no observation at all.
	seed(check{-time.Hour, `{"path_key":""}`})

	cutoff := now.Add(-24 * time.Hour)
	var observations []pathQualityObservation
	if err := db.Raw(pathQualityQuery("sqlite"), cutoff, cutoff, cutoff, cutoff).
		Scan(&observations).Error; err != nil {
		t.Fatalf("pathQualityQuery failed on sqlite: %v", err)
	}
	got := make(map[string]bool, len(observations))
	for _, observation := range observations {
		got[observation.PathKey] = true
	}
	for _, want := range []string{"path-a", "path-b", "path-c"} {
		if !got[want] {
			t.Errorf("observation %q missing; got %v", want, got)
		}
	}
	if len(observations) != 3 {
		t.Errorf("observations = %d (%v), want exactly the 3 valid paths", len(observations), got)
	}
}
