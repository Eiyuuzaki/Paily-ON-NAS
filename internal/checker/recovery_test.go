package checker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

func TestNewWorkClampsRegionCheckedAt(t *testing.T) {
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	future := at.Add(48 * time.Hour)
	ancient := at.Add(-10000 * time.Hour)
	region := "HK"
	results := []api.CheckResult{
		{NodeId: uuid.New(), CheckedAt: &future, Deep: &api.CheckDeepResult{Region: &region}},
		{NodeId: uuid.New(), CheckedAt: &ancient, Deep: &api.CheckDeepResult{Region: &region}},
		{NodeId: uuid.New(), Deep: &api.CheckDeepResult{Region: &region}},
	}

	identityID := results[0].NodeId
	identities := map[uuid.UUID]RegionIdentity{
		identityID: {RawServer: "node.example", SNI: "node.example", Port: 443, Protocol: "vless"},
	}
	work, err := newWork(uuid.New(), at, results, identities)
	if err != nil {
		t.Fatal(err)
	}
	var evidence regionEvidence
	if err := json.Unmarshal(work.Payload, &evidence); err != nil {
		t.Fatal(err)
	}

	if evidence.Identities[identityID] != identities[identityID] {
		t.Errorf("identity round-trip = %+v, want %+v", evidence.Identities[identityID], identities[identityID])
	}
	want := []time.Time{at, at.Add(-maxCheckAge), at}
	for i, result := range results {
		got := evidence.CheckedAt[result.NodeId]
		if !got.Equal(want[i]) {
			t.Errorf("result %d checked_at = %v, want %v", i, got, want[i])
		}
	}
}

func recoveryWorkRow(id uuid.UUID, created time.Time, payload []byte, attempts int) dbtest.Row {
	return dbtest.Row{id.String(), created, payload, false, nil, attempts, "", nil}
}

func recoveryRunRow(id uuid.UUID, completed time.Time) dbtest.Row {
	return dbtest.Row{id.String(), "example", 0, completed}
}

func TestProcessNextRecordsNonTerminalFailure(t *testing.T) {
	runID := uuid.New()
	now := time.Now()
	steps := []dbtest.Step{
		{
			SQL:     `FROM "check_works"`,
			Columns: "run_id created_at payload breaker_done finished_at attempts last_error dead_lettered_at",
			Rows:    []dbtest.Row{recoveryWorkRow(runID, now, []byte("not-json"), 0)},
		},
		{
			SQL:     `FROM "checker_runs"`,
			Columns: "id checker_tag node_count completed_at",
			Rows:    []dbtest.Row{recoveryRunRow(runID, now)},
		},
		{SQL: `UPDATE "check_works"`, Write: true},
	}
	db := dbtest.Open(t, steps...)
	h := NewHandler(db, nil, nil, NoopScoring{}, NoopCacheRebuild{}, nil)

	more, err := h.processNext(context.Background())
	if more {
		t.Fatal("failed round below the cap must not request immediate progression")
	}
	if err == nil {
		t.Fatal("invalid payload must remain an error below the attempt cap")
	}
}

func TestProcessNextDeadLettersAndAdvancesToNextRound(t *testing.T) {
	firstRun := uuid.New()
	secondRun := uuid.New()
	now := time.Now()
	steps := []dbtest.Step{
		{
			SQL:     `FROM "check_works"`,
			Columns: "run_id created_at payload breaker_done finished_at attempts last_error dead_lettered_at",
			Rows:    []dbtest.Row{recoveryWorkRow(firstRun, now, []byte("not-json"), 4)},
		},
		{
			SQL:     `FROM "checker_runs"`,
			Columns: "id checker_tag node_count completed_at",
			Rows:    []dbtest.Row{recoveryRunRow(firstRun, now)},
		},
		{SQL: `UPDATE "check_works"`, Write: true},
		// F1-7: the dead-letter tail runs CF assignment; fail it fast so
		// the tail warns and still triggers the rebuild.
		{SQL: "BEGIN", Write: true, Err: dbtest.ErrRead},

		{
			SQL:     `FROM "check_works"`,
			Columns: "run_id created_at payload breaker_done finished_at attempts last_error dead_lettered_at",
			Rows:    []dbtest.Row{recoveryWorkRow(secondRun, now.Add(time.Second), []byte("not-json"), 0)},
		},
		{
			SQL:     `FROM "checker_runs"`,
			Columns: "id checker_tag node_count completed_at",
			Rows:    []dbtest.Row{recoveryRunRow(secondRun, now.Add(time.Second))},
		},
		{SQL: `UPDATE "check_works"`, Write: true},
	}
	db := dbtest.Open(t, steps...)
	h := NewHandler(db, nil, nil, NoopScoring{}, NoopCacheRebuild{}, nil)

	more, err := h.processNext(context.Background())
	if err != nil || !more {
		t.Fatalf("dead-lettered round should permit immediate progression, more=%v err=%v", more, err)
	}

	more, err = h.processNext(context.Background())
	if more {
		t.Fatal("the second poison round is below the cap")
	}
	if err == nil {
		t.Fatal("the second poison round should return its processing error")
	}
}

func TestProcessNextDeadLettersAlreadyExhaustedHead(t *testing.T) {
	runID := uuid.New()
	now := time.Now()
	steps := []dbtest.Step{
		{
			SQL:     `FROM "check_works"`,
			Columns: "run_id created_at payload breaker_done finished_at attempts last_error dead_lettered_at",
			Rows:    []dbtest.Row{recoveryWorkRow(runID, now, []byte("not-json"), checkWorkMaxAttempts)},
		},
		{SQL: `UPDATE "check_works"`, Write: true},
		// F1-7: dead-letter tail CF assignment, failed fast (see above).
		{SQL: "BEGIN", Write: true, Err: dbtest.ErrRead},
	}
	db := dbtest.Open(t, steps...)
	h := NewHandler(db, nil, nil, NoopScoring{}, NoopCacheRebuild{}, nil)

	more, err := h.processNext(context.Background())
	if err != nil || !more {
		t.Fatalf("already-exhausted head should be dead-lettered, more=%v err=%v", more, err)
	}
}

func TestCheckWorkHasAttemptFields(t *testing.T) {
	var work model.CheckWork
	if work.Attempts != 0 || work.LastError != "" || work.DeadLetteredAt != nil {
		t.Fatal("CheckWork attempt fields should have their zero values")
	}
}
