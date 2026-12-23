package checker

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R12/A-1: probeSetQuery must actually execute on SQLite, not merely
// contain the right substrings. The double-CASE egress expression was
// syntactically invalid in both dialects and no test ran the query.
func TestProbeSetQueryExecutesOnSQLite(t *testing.T) {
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
		`CREATE TABLE nodes (
			id text PRIMARY KEY, server text, region text, raw text,
			alive boolean, score real, cf_account_id text,
			created_at datetime, archived_at datetime,
			last_probe_at datetime, last_direct_check_at datetime)`,
		`CREATE TABLE node_deep_checks (
			id integer PRIMARY KEY, node_id text, source text, metadata text)`,
		`CREATE TABLE node_initial_checks (
			id integer PRIMARY KEY, node_id text, checked_at datetime,
			latency_ms integer)`,
		`CREATE TABLE configs (key text PRIMARY KEY, value text)`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			t.Fatalf("ddl: %v", err)
		}
	}

	aliveID := uuid.New()
	deadID := uuid.New()
	now := time.Now().UTC()
	// One alive Worker-entry node (IP server + SNI in raw, exercising the
	// egress-key CASE) and one never-checked dead node inside probation.
	if err := db.Exec(`INSERT INTO nodes
		(id, server, region, raw, alive, score, created_at)
		VALUES (?, '203.0.113.7', 'HK', '{"servername":"relay.example.com"}', true, 0.9, ?)`,
		aliveID.String(), now.Add(-72*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO nodes
		(id, server, region, raw, alive, score, created_at)
		VALUES (?, 'dead.example.com', 'HK', '{}', false, 0, ?)`,
		deadID.String(), now.Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}

	var rows []struct{ ID string }
	// Argument order mirrors GetNodes.
	if err := db.Raw(probeSetQuery("sqlite"),
		3, 2, 2, 3, 6, true, 70, 4,
		now.Add(-24*time.Hour), "", now.Format("2006-01-02"),
	).Scan(&rows).Error; err != nil {
		t.Fatalf("probeSetQuery(sqlite) execution: %v", err)
	}
	found := map[string]bool{}
	for _, r := range rows {
		found[r.ID] = true
	}
	if !found[aliveID.String()] {
		t.Errorf("alive node missing from probe set: %+v", rows)
	}
	if !found[deadID.String()] {
		t.Errorf("never-checked dead node missing from probe set: %+v", rows)
	}

	// Pin the egress_key VALUES, not just that the query executes: a
	// semantically wrong CASE (grouping/region/fallback changed) that
	// still runs must go red. Sibling entry IP + same SNI + same region
	// collapses onto the alive node's key; same SNI in another region
	// keys apart; a domain server carrying an SNI is not a Worker entry
	// and keys by its own server, as does the SNI-less dead node.
	siblingID := uuid.New()
	otherRegionID := uuid.New()
	domainID := uuid.New()
	for _, ins := range []struct {
		id     uuid.UUID
		server string
		region string
	}{
		{siblingID, "203.0.113.8", "HK"},
		{otherRegionID, "203.0.113.9", "JP"},
		{domainID, "entry.example.com", "HK"},
	} {
		if err := db.Exec(`INSERT INTO nodes
			(id, server, region, raw, alive, score, created_at)
			VALUES (?, ?, ?, '{"servername":"relay.example.com"}', true, 0.9, ?)`,
			ins.id.String(), ins.server, ins.region, now.Add(-72*time.Hour)).Error; err != nil {
			t.Fatal(err)
		}
	}
	var keyRows []struct {
		ID        string
		EgressKey string
	}
	if err := db.Raw(`SELECT id, ` + egressKeyExpr("sqlite") + ` AS egress_key FROM nodes`).
		Scan(&keyRows).Error; err != nil {
		t.Fatalf("egressKeyExpr(sqlite) execution: %v", err)
	}
	keys := map[string]string{}
	for _, r := range keyRows {
		keys[r.ID] = r.EgressKey
	}
	for id, want := range map[uuid.UUID]string{
		aliveID:       "relay.example.com|HK",
		siblingID:     "relay.example.com|HK",
		otherRegionID: "relay.example.com|JP",
		domainID:      "entry.example.com",
		deadID:        "dead.example.com",
	} {
		if got := keys[id.String()]; got != want {
			t.Errorf("egress_key[%s] = %q, want %q", id, got, want)
		}
	}
}

// R12/A-5: absurd probation hours clamp instead of overflowing Duration.
func TestClampProbationHours(t *testing.T) {
	cases := []struct{ in, want int }{
		{-5, 0},
		{0, 0},
		{24, 24},
		{24 * 365 * 5, 24 * 365 * 5},
		{math.MaxInt, 24 * 365 * 5},
	}
	for _, c := range cases {
		if got := clampProbationHours(c.in); got != c.want {
			t.Errorf("clampProbationHours(%d) = %d, want %d", c.in, got, c.want)
		}
	}
	// The clamped value must survive the Duration conversion at the
	// call site without wrapping.
	if d := time.Duration(clampProbationHours(math.MaxInt)) * time.Hour; d <= 0 {
		t.Errorf("clamped probation duration = %v, want positive", d)
	}
}

// R12/A-10: a persisted scoring failure that lands in the current deep
// set stays on the old round's list (unscored by the retry pass) until
// the current round's checkpoint commits; only then is it cleared, and
// the current run's own freshly checkpointed list is never touched.
func TestScoringFailureDeepHandoffKeepsRecordUntilCheckpoint(t *testing.T) {
	deepID := uuid.MustParse("00000000-0000-0000-0000-000000000010")
	otherID := uuid.MustParse("00000000-0000-0000-0000-000000000011")
	deepSet := map[uuid.UUID]struct{}{deepID: {}}
	scorer := &retryTestScorer{
		failuresLeft: make(map[uuid.UUID]int),
		calls:        make(map[uuid.UUID]int),
	}
	encoded := deepID.String() + "," + otherID.String()
	remaining := retryFailedScoreIDs(context.Background(), scorer, "example", encoded, deepSet)
	if remaining != deepID.String() {
		t.Fatalf("remaining = %q, want deep ID kept %q", remaining, deepID.String())
	}
	if scorer.calls[deepID] != 0 {
		t.Fatalf("deep ID scored by retry pass %d times, want 0", scorer.calls[deepID])
	}
	if scorer.calls[otherID] != 1 {
		t.Fatalf("non-deep ID scored %d times, want 1", scorer.calls[otherID])
	}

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
	if err := db.Exec(`CREATE TABLE check_works (
		run_id text PRIMARY KEY, scoring_failed_ids text NOT NULL DEFAULT '')`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE checker_runs (
		run_id text PRIMARY KEY, id text, checker_tag text NOT NULL DEFAULT '')`).Error; err != nil {
		t.Fatal(err)
	}
	oldRun := uuid.New()
	currentRun := uuid.New()
	// Old round still records the deep ID plus an unrelated failure;
	// the current round's checkpoint records the deep ID as failed.
	if err := db.Exec(`INSERT INTO check_works (run_id, scoring_failed_ids) VALUES (?, ?), (?, ?)`,
		oldRun.String(), deepID.String()+","+otherID.String(),
		currentRun.String(), deepID.String()).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO checker_runs (run_id, id, checker_tag) VALUES (?, ?, ?), (?, ?, ?)`,
		oldRun.String(), oldRun.String(), "example",
		currentRun.String(), currentRun.String(), "example").Error; err != nil {
		t.Fatal(err)
	}
	if err := clearPersistedScoringFailuresForDeep(context.Background(), db, currentRun, "example", deepSet); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var rows []struct {
		RunID            string
		ScoringFailedIDs string
	}
	if err := db.Raw(`SELECT run_id, scoring_failed_ids FROM check_works`).Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		got[r.RunID] = r.ScoringFailedIDs
	}
	if got[oldRun.String()] != otherID.String() {
		t.Errorf("old round list = %q, want only unrelated %q", got[oldRun.String()], otherID.String())
	}
	if got[currentRun.String()] != deepID.String() {
		t.Errorf("current round list = %q, want untouched %q", got[currentRun.String()], deepID.String())
	}
}
