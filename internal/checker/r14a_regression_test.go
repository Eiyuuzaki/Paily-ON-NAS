package checker

import (
	"context"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openR14TestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, ddl := range []string{
		`CREATE TABLE check_works (
			run_id text PRIMARY KEY, scoring_failed_ids text NOT NULL DEFAULT '')`,
		`CREATE TABLE checker_runs (
			run_id text PRIMARY KEY, id text, checker_tag text NOT NULL DEFAULT '')`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			t.Fatalf("ddl: %v", err)
		}
	}
	return db
}

// R14/A3-1: ws/http nodes without opts must still get a Host header
// pointing at the original hostname after server pinning.
func TestR14PinRawServerCreatesOptsForWSHTTP(t *testing.T) {
	const (
		host     = "edge.example.com"
		pinnedIP = "203.0.113.9"
	)

	wsRaw := map[string]interface{}{"network": "ws"}
	pinRawServer(wsRaw, pinnedIP, host)
	if wsRaw["server"] != pinnedIP {
		t.Fatalf("ws server = %v, want %q", wsRaw["server"], pinnedIP)
	}
	wsOpts, _ := wsRaw["ws-opts"].(map[string]interface{})
	if wsOpts == nil {
		t.Fatal("ws-opts not synthesized for ws network")
	}
	wsHeaders, _ := wsOpts["headers"].(map[string]interface{})
	if wsHeaders == nil || wsHeaders["Host"] != host {
		t.Fatalf("ws-opts headers.Host = %v, want %q", wsHeaders["Host"], host)
	}

	httpRaw := map[string]interface{}{"network": "http"}
	pinRawServer(httpRaw, pinnedIP, host)
	httpOpts, _ := httpRaw["http-opts"].(map[string]interface{})
	if httpOpts == nil {
		t.Fatal("http-opts not synthesized for http network")
	}
	httpHeaders, _ := httpOpts["headers"].(map[string]interface{})
	if httpHeaders == nil || httpHeaders["Host"] != host {
		t.Fatalf("http-opts headers.Host = %v, want %q", httpHeaders["Host"], host)
	}

	tcpRaw := map[string]interface{}{"network": "tcp"}
	pinRawServer(tcpRaw, pinnedIP, host)
	if _, ok := tcpRaw["ws-opts"]; ok {
		t.Fatal("tcp raw must not synthesize ws-opts")
	}
	if _, ok := tcpRaw["http-opts"]; ok {
		t.Fatal("tcp raw must not synthesize http-opts")
	}

	existingRaw := map[string]interface{}{
		"network": "ws",
		"ws-opts": map[string]interface{}{
			"headers": map[string]interface{}{"Host": "custom.example.com"},
		},
	}
	pinRawServer(existingRaw, pinnedIP, host)
	existingOpts, _ := existingRaw["ws-opts"].(map[string]interface{})
	if existingOpts == nil {
		t.Fatal("existing ws-opts lost")
	}
	existingHeaders, _ := existingOpts["headers"].(map[string]interface{})
	if existingHeaders == nil || existingHeaders["Host"] != "custom.example.com" {
		t.Fatalf("existing ws-opts Host overwritten: %v", existingHeaders["Host"])
	}
}

// R14/A3-2: clearing and retrying failure lists must be scoped to the
// tag that measured them so a cross-tag round cannot swallow them.
func TestR14ScoringFailuresCrossTagPreserved(t *testing.T) {
	ctx := context.Background()
	db := openR14TestDB(t)

	deepID := uuid.MustParse("00000000-0000-0000-0000-000000000020")
	deepSet := map[uuid.UUID]struct{}{deepID: {}}
	oldRun := uuid.New()
	currentRun := uuid.New()

	if err := db.Exec(`INSERT INTO checker_runs (run_id, id, checker_tag) VALUES (?, ?, ?), (?, ?, ?)`,
		oldRun.String(), oldRun.String(), "tagA",
		currentRun.String(), currentRun.String(), "tagB").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO check_works (run_id, scoring_failed_ids) VALUES (?, ?), (?, ?)`,
		oldRun.String(), deepID.String(),
		currentRun.String(), deepID.String()).Error; err != nil {
		t.Fatal(err)
	}

	if err := clearPersistedScoringFailuresForDeep(ctx, db, currentRun, "tagB", deepSet); err != nil {
		t.Fatal(err)
	}
	if got := readR14FailedList(t, db, oldRun); got != deepID.String() {
		t.Fatalf("tagA list after tagB clear = %q, want %q", got, deepID.String())
	}

	if err := clearPersistedScoringFailuresForDeep(ctx, db, currentRun, "tagA", deepSet); err != nil {
		t.Fatal(err)
	}
	if got := readR14FailedList(t, db, oldRun); got != "" {
		t.Fatalf("tagA list after tagA clear = %q, want empty", got)
	}

	if err := db.Exec(`UPDATE check_works SET scoring_failed_ids = ? WHERE run_id = ?`,
		deepID.String(), oldRun.String()).Error; err != nil {
		t.Fatal(err)
	}

	scorer := &retryTestScorer{
		failuresLeft: make(map[uuid.UUID]int),
		calls:        make(map[uuid.UUID]int),
	}
	if err := retryPersistedScoringFailures(ctx, db, scorer, "tagB", deepSet); err != nil {
		t.Fatal(err)
	}
	if scorer.calls[deepID] != 1 {
		t.Fatalf("deep ID scored %d times by cross-tag retry, want 1", scorer.calls[deepID])
	}
	if got := readR14FailedList(t, db, oldRun); got != "" {
		t.Fatalf("tagA list after retry = %q, want empty", got)
	}
}

func readR14FailedList(t *testing.T, db *gorm.DB, runID uuid.UUID) string {
	t.Helper()
	var rows []struct {
		ScoringFailedIDs string
	}
	if err := db.Raw(`SELECT scoring_failed_ids FROM check_works WHERE run_id = ?`, runID.String()).Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatalf("check_works row %s missing", runID)
	}
	return rows[0].ScoringFailedIDs
}
