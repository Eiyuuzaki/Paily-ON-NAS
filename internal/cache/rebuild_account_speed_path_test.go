package cache

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openRebuildTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cache.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.Config{}, &model.Node{}, &model.NodeTagScore{},
		&model.NodeInitialCheck{}, &model.NodeDeepCheck{},
		&model.Source{}, &model.NodeSource{}, &model.Sponsor{},
		&model.CFAccount{}, &model.CheckerRun{},
	); err != nil {
		t.Fatal(err)
	}
	return db
}

func rebuildVMessNode(t *testing.T, server, sni string) model.Node {
	t.Helper()
	rawMap := map[string]any{
		"name": "test", "type": "vmess", "server": server, "port": 443,
		"uuid": uuid.New().String(), "tls": true,
	}
	if sni != "" {
		rawMap["servername"] = sni
	}
	raw, err := json.Marshal(rawMap)
	if err != nil {
		t.Fatal(err)
	}
	return model.Node{
		ID: uuid.New(), Hash: uuid.New().String(),
		Server: server, Port: 443, Protocol: "vmess", Raw: string(raw),
		Region: "HK", Alive: true, Score: 0.9, EffLatencyMs: 50, TrustTier: "public",
	}
}

func cacheEntryByID(entries []*NodeCacheEntry, id uuid.UUID) *NodeCacheEntry {
	for _, e := range entries {
		if e.ID == id {
			return e
		}
	}
	return nil
}

func TestRebuildOwnerlessNodeFollowsClaimedAccountState(t *testing.T) {
	db := openRebuildTestDB(t)
	accountID := uuid.New()
	account := model.CFAccount{
		ID: accountID, Name: "A", Role: "backup",
		NodeHosts: "ownerless.example.com", Enabled: false,
	}
	if err := db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	exact := rebuildVMessNode(t, "192.0.2.11", "ownerless.example.com")
	suffix := rebuildVMessNode(t, "192.0.2.12", "edge.ownerless.example.com")
	exactServername := rebuildVMessNode(t, "192.0.2.13", "unclaimed.example.com")
	for _, n := range []model.Node{exact, suffix, exactServername} {
		if err := db.Create(&n).Error; err != nil {
			t.Fatal(err)
		}
	}

	c := &AliveCache{}
	rebuild := func() {
		t.Helper()
		if err := Rebuild(context.Background(), db, &config.Config{}, c); err != nil {
			t.Fatalf("Rebuild: %v", err)
		}
	}
	rebuild()
	entries := c.All()
	if cacheEntryByID(entries, exact.ID) != nil || cacheEntryByID(entries, suffix.ID) != nil {
		t.Fatalf("disabled account's ownerless nodes still cached: %+v", entries)
	}
	if cacheEntryByID(entries, exactServername.ID) == nil {
		t.Fatal("unassociated ordinary node was evicted")
	}

	if err := db.Model(&model.CFAccount{}).Where("id = ?", accountID).Update("enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	rebuild()
	if cacheEntryByID(c.All(), exact.ID) == nil || cacheEntryByID(c.All(), suffix.ID) == nil {
		t.Fatal("enabled account's ownerless nodes missing")
	}

	today := time.Now().UTC().Format("2006-01-02")
	for _, kv := range []model.Config{
		{Key: cfquota.DayKey, Value: today},
		{Key: cfquota.IDsKey, Value: accountID.String()},
	} {
		if err := db.Create(&kv).Error; err != nil {
			t.Fatal(err)
		}
	}
	rebuild()
	entries = c.All()
	if cacheEntryByID(entries, exact.ID) != nil || cacheEntryByID(entries, suffix.ID) != nil {
		t.Fatalf("exhausted account's ownerless nodes still cached: %+v", entries)
	}
	if cacheEntryByID(entries, exactServername.ID) == nil {
		t.Fatal("unassociated ordinary node dropped during exhausted filter")
	}
}

func TestRebuildSpeedWindowRetainsThreeDayReadingAt24hRefresh(t *testing.T) {
	db := openRebuildTestDB(t)
	if err := db.Create(&model.Config{Key: "check_speed_refresh_hours", Value: "24"}).Error; err != nil {
		t.Fatal(err)
	}
	n := rebuildVMessNode(t, "192.0.2.21", "")
	if err := db.Create(&n).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	speedAt := now.Add(-72 * time.Hour)
	rows := []model.NodeDeepCheck{
		{NodeID: n.ID, CheckerTag: "default", Source: "direct", SpeedKbps: 4321, StreamingResult: "{}", Metadata: "{}", CheckedAt: speedAt},
		{NodeID: n.ID, CheckerTag: "default", Source: "direct", SpeedKbps: 0, StreamingResult: "{}", Metadata: "{}", CheckedAt: now},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	c := &AliveCache{}
	if err := Rebuild(context.Background(), db, &config.Config{}, c); err != nil {
		t.Fatal(err)
	}
	got := cacheEntryByID(c.ForTag("default"), n.ID)
	if got == nil || got.SpeedKbps != 4321 {
		t.Fatalf("3-day speed reading lost with refresh=24h: %+v", got)
	}
	if !got.SpeedCheckedAt.Equal(speedAt) {
		t.Fatalf("SpeedCheckedAt = %v, want %v", got.SpeedCheckedAt, speedAt)
	}
}

func TestRebuildMergeGlobalUsesPathCheckedAt(t *testing.T) {
	db := openRebuildTestDB(t)
	base := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	t0, t1, t2 := base, base.Add(2*time.Hour), base.Add(4*time.Hour)

	recovered := rebuildVMessNode(t, "192.0.2.31", "")
	newlyFailed := rebuildVMessNode(t, "192.0.2.32", "")
	nodes := []model.Node{recovered, newlyFailed}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		for _, tag := range []string{"alpha", "beta"} {
			if err := db.Create(&model.NodeTagScore{NodeID: n.ID, CheckerTag: tag, Score: 0.8}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	deep := []model.NodeDeepCheck{
		{NodeID: recovered.ID, CheckerTag: "alpha", Source: "direct", Metadata: `{"path_ok":false}`, StreamingResult: "{}", CheckedAt: t0},
		{NodeID: recovered.ID, CheckerTag: "alpha", Source: "direct", Metadata: `{"round":"latency"}`, StreamingResult: "{}", CheckedAt: t2},
		{NodeID: recovered.ID, CheckerTag: "beta", Source: "direct", Metadata: `{"path_ok":true}`, StreamingResult: "{}", CheckedAt: t1},
		{NodeID: newlyFailed.ID, CheckerTag: "alpha", Source: "direct", Metadata: `{"path_ok":true}`, StreamingResult: "{}", CheckedAt: t0},
		{NodeID: newlyFailed.ID, CheckerTag: "alpha", Source: "direct", Metadata: `{"round":"latency"}`, StreamingResult: "{}", CheckedAt: t2},
		{NodeID: newlyFailed.ID, CheckerTag: "beta", Source: "direct", Metadata: `{"path_ok":false}`, StreamingResult: "{}", CheckedAt: t1},
	}
	if err := db.Create(&deep).Error; err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Checkers: []config.CheckerEntry{{Tag: "alpha"}, {Tag: "beta"}}}
	c := &AliveCache{}
	if err := Rebuild(context.Background(), db, cfg, c); err != nil {
		t.Fatal(err)
	}

	alphaRec := cacheEntryByID(c.ForTag("alpha"), recovered.ID)
	betaRec := cacheEntryByID(c.ForTag("beta"), recovered.ID)
	if alphaRec == nil || betaRec == nil || !alphaRec.PathCheckedAt.Equal(t0) || !betaRec.PathCheckedAt.Equal(t1) {
		t.Fatalf("per-tag PathCheckedAt not from path rows: alpha=%+v beta=%+v", alphaRec, betaRec)
	}
	global := c.All()
	gotRec := cacheEntryByID(global, recovered.ID)
	if gotRec == nil || !gotRec.PathChecked || !gotRec.PathVerified || !gotRec.PathCheckedAt.Equal(t1) {
		t.Fatalf("old failure borrowed newer deep row timestamp over newer success: %+v", gotRec)
	}
	if !gotRec.EvidenceCheckedAt.Equal(t2) {
		t.Fatalf("base EvidenceCheckedAt = %v, want newer non-path row %v", gotRec.EvidenceCheckedAt, t2)
	}
	gotFail := cacheEntryByID(global, newlyFailed.ID)
	if gotFail == nil || !gotFail.PathChecked || gotFail.PathVerified || !gotFail.PathCheckedAt.Equal(t1) {
		t.Fatalf("old success borrowed newer deep row timestamp over newer failure: %+v", gotFail)
	}
}

func TestRebuildOwnerlessAmbiguousHostNotDroppedByDisabledClaimant(t *testing.T) {
	db := openRebuildTestDB(t)
	accA, accB := uuid.New(), uuid.New()
	accounts := []model.CFAccount{
		{ID: accA, Name: "A", Role: "backup", NodeHosts: "shared.example.com", Enabled: false},
		{ID: accB, Name: "B", Role: "backup", NodeHosts: "shared.example.com", Enabled: true},
	}
	if err := db.Create(&accounts).Error; err != nil {
		t.Fatal(err)
	}
	shared := rebuildVMessNode(t, "192.0.2.41", "shared.example.com")
	unrelated := rebuildVMessNode(t, "192.0.2.42", "other.example.com")
	for _, n := range []model.Node{shared, unrelated} {
		if err := db.Create(&n).Error; err != nil {
			t.Fatal(err)
		}
	}

	c := &AliveCache{}
	if err := Rebuild(context.Background(), db, &config.Config{}, c); err != nil {
		t.Fatal(err)
	}
	entries := c.All()
	if cacheEntryByID(entries, shared.ID) == nil {
		t.Fatal("ambiguous shared SNI must stay ownerless and survive disabled claimant")
	}
	if cacheEntryByID(entries, unrelated.ID) == nil {
		t.Fatal("unrelated SNI must not be affected")
	}
}

func TestRebuildOwnerlessLongestHostWinsOverBroadDisabledClaimant(t *testing.T) {
	t.Run("broad disabled vs specific enabled", func(t *testing.T) {
		db := openRebuildTestDB(t)
		broadID, specificID := uuid.New(), uuid.New()
		accounts := []model.CFAccount{
			{ID: broadID, Name: "Broad", Role: "backup", NodeHosts: "example.com", Enabled: false},
			{ID: specificID, Name: "Specific", Role: "backup", NodeHosts: "svc.example.com", Enabled: true},
		}
		if err := db.Create(&accounts).Error; err != nil {
			t.Fatal(err)
		}
		broadOnly := rebuildVMessNode(t, "192.0.2.51", "edge.example.com")
		specificNode := rebuildVMessNode(t, "192.0.2.52", "x.svc.example.com")
		specificExact := rebuildVMessNode(t, "192.0.2.53", "svc.example.com")
		for _, n := range []model.Node{broadOnly, specificNode, specificExact} {
			if err := db.Create(&n).Error; err != nil {
				t.Fatal(err)
			}
		}
		c := &AliveCache{}
		if err := Rebuild(context.Background(), db, &config.Config{}, c); err != nil {
			t.Fatal(err)
		}
		entries := c.All()
		if cacheEntryByID(entries, broadOnly.ID) != nil {
			t.Fatal("node uniquely owned by disabled broad account must be dropped")
		}
		if cacheEntryByID(entries, specificNode.ID) == nil || cacheEntryByID(entries, specificExact.ID) == nil {
			t.Fatal("longest match to enabled specific account must not be dropped by broad disabled account")
		}
	})

	t.Run("broad enabled vs specific disabled", func(t *testing.T) {
		db := openRebuildTestDB(t)
		broadID, specificID := uuid.New(), uuid.New()
		accounts := []model.CFAccount{
			{ID: broadID, Name: "Broad", Role: "backup", NodeHosts: "example.com", Enabled: true},
			{ID: specificID, Name: "Specific", Role: "backup", NodeHosts: "svc.example.com", Enabled: false},
		}
		if err := db.Create(&accounts).Error; err != nil {
			t.Fatal(err)
		}
		broadOnly := rebuildVMessNode(t, "192.0.2.61", "edge.example.com")
		specificNode := rebuildVMessNode(t, "192.0.2.62", "x.svc.example.com")
		for _, n := range []model.Node{broadOnly, specificNode} {
			if err := db.Create(&n).Error; err != nil {
				t.Fatal(err)
			}
		}
		c := &AliveCache{}
		if err := Rebuild(context.Background(), db, &config.Config{}, c); err != nil {
			t.Fatal(err)
		}
		entries := c.All()
		if cacheEntryByID(entries, broadOnly.ID) == nil {
			t.Fatal("broad enabled owner's node must be kept")
		}
		if cacheEntryByID(entries, specificNode.ID) != nil {
			t.Fatal("longest match to disabled specific account must be dropped")
		}
	})
}
