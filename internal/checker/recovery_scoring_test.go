package checker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

type countingScoring struct {
	tagCalls int
}

func (s *countingScoring) ComputeAndUpdateScore(_ context.Context, _ uuid.UUID) error {
	return nil
}

func (s *countingScoring) ComputeAndUpdateTagScore(_ context.Context, _ uuid.UUID, _ string) error {
	s.tagCalls++
	return nil
}

func scoringWorkPayload(t *testing.T) []byte {
	t.Helper()
	payload, err := json.Marshal(regionEvidence{
		Regions:   map[uuid.UUID]string{},
		Sources:   map[uuid.UUID]string{},
		Egress:    map[uuid.UUID]string{},
		CheckedAt: map[uuid.UUID]time.Time{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func scoringRecoveryWorkRow(id uuid.UUID, created time.Time, payload []byte, scoringDone bool) dbtest.Row {
	return dbtest.Row{id.String(), created, payload, true, scoringDone, nil, 0, "", nil}
}

func scoringRecoverySteps(runID, nodeID uuid.UUID, created time.Time, payload []byte, scoringDone bool, badVote bool) []dbtest.Step {
	votes := dbtest.Row{nodeID.String(), 1, 0}
	if badVote {
		votes = dbtest.Row{nodeID.String(), 0, 1}
	}
	steps := []dbtest.Step{
		{
			SQL:     `FROM "check_works"`,
			Columns: "run_id created_at payload breaker_done scoring_done finished_at attempts last_error dead_lettered_at",
			Rows:    []dbtest.Row{scoringRecoveryWorkRow(runID, created, payload, scoringDone)},
		},
		{
			SQL:     `FROM "checker_runs"`,
			Columns: "id checker_tag node_count completed_at",
			Rows:    []dbtest.Row{recoveryRunRow(runID, created)},
		},
		{SQL: `FROM "node_initial_checks"`, Columns: "node_id", Rows: []dbtest.Row{{nodeID.String()}}},
		{SQL: `FROM "node_deep_checks"`, Columns: "node_id", Rows: []dbtest.Row{{nodeID.String()}}},
		{SQL: `last_probe_at`, Write: true},
		{SQL: `last_direct_check_at`, Write: true},
		// RecomputeConfidence keyset-pages the alive pool and pre-locks
		// each page id-ordered inside a transaction (reaudit5 L4/M5).
		{SQL: `SELECT id FROM "nodes" WHERE archived_at IS NULL ORDER BY id LIMIT`, Columns: "id", Rows: []dbtest.Row{{nodeID.String()}}},
		{SQL: `BEGIN`, Write: true},
		{SQL: `FOR NO KEY UPDATE`, Columns: "id", Rows: []dbtest.Row{{nodeID.String()}}},
		{SQL: `WITH rounds`, Write: true},
		{SQL: `COMMIT`, Write: true},
		{SQL: `FROM "configs"`, Columns: "key value"},
		{SQL: `BEGIN`, Write: true},
		{SQL: `FOR UPDATE`, Columns: "id", Rows: []dbtest.Row{{nodeID.String()}}},
		{SQL: `WITH ranked AS`, Columns: "node_id ok_count bad_count", Rows: []dbtest.Row{votes}},
		{SQL: `UPDATE "nodes"`, Write: true},
		{SQL: `COMMIT`, Write: true},
		{SQL: `FROM "nodes"`, Columns: "id"},
		{SQL: `entry_ips`, Columns: "id sni colo"},
	}
	if !scoringDone {
		steps = append(steps,
			dbtest.Step{SQL: `scoring_failed_ids`, Columns: "run_id checker_tag scoring_failed_ids"},
			dbtest.Step{SQL: `scoring_done`, Write: true},
			// R12/A-10: after the checkpoint, deep IDs are cleared from
			// earlier rounds' failure lists.
			dbtest.Step{SQL: `scoring_failed_ids <> '' AND cw.run_id`, Columns: "run_id checker_tag scoring_failed_ids"},
		)
	}
	if badVote {
		steps = append(steps,
			dbtest.Step{SQL: `FROM "node_sources"`, Err: dbtest.ErrRead},
			dbtest.Step{SQL: `UPDATE "check_works"`, Write: true},
		)
		return steps
	}
	// Account assignment fails at transaction start; convergence is log-only.
	steps = append(steps,
		dbtest.Step{SQL: `BEGIN`, Write: true, Err: dbtest.ErrRead},
		dbtest.Step{SQL: `UPDATE "check_works"`, Write: true},
	)
	return steps
}

func TestProcessRoundSkipsScoringWhenScoringDone(t *testing.T) {
	runID, nodeID := uuid.New(), uuid.New()
	now := time.Now().UTC()
	scorer := &countingScoring{}
	db := dbtest.Open(t, scoringRecoverySteps(runID, nodeID, now, scoringWorkPayload(t), true, false)...)
	h := NewHandler(db, nil, nil, scorer, NoopCacheRebuild{}, nil)

	more, err := h.processNext(context.Background())
	if err != nil || !more {
		t.Fatalf("completed scoring round should finish, more=%v err=%v", more, err)
	}
	if scorer.tagCalls != 0 {
		t.Fatalf("scoring called %d times for a completed scoring stage", scorer.tagCalls)
	}
}

func TestProcessRoundSetsScoringDoneBeforeDeadHandling(t *testing.T) {
	runID, nodeID := uuid.New(), uuid.New()
	now := time.Now().UTC()
	scorer := &countingScoring{}
	db := dbtest.Open(t, scoringRecoverySteps(runID, nodeID, now, scoringWorkPayload(t), false, true)...)
	h := NewHandler(db, nil, nil, scorer, NoopCacheRebuild{}, nil)

	more, err := h.processNext(context.Background())
	if more {
		t.Fatal("failed round below the attempt cap must not request immediate progression")
	}
	if err == nil {
		t.Fatal("dead handling failure should be returned")
	}
	if scorer.tagCalls != 1 {
		t.Fatalf("scoring calls = %d, want 1", scorer.tagCalls)
	}
}

var _ ScoringPort = (*countingScoring)(nil)
