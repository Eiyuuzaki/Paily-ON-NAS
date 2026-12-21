package checker

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

type retryTestScorer struct {
	failuresLeft map[uuid.UUID]int
	calls        map[uuid.UUID]int
}

func (s *retryTestScorer) ComputeAndUpdateTagScore(_ context.Context, id uuid.UUID, _ string) error {
	s.calls[id]++
	if s.failuresLeft[id] > 0 {
		s.failuresLeft[id]--
		return errors.New("score failed")
	}
	return nil
}

func TestScoreDeepNodesRetriesOnce(t *testing.T) {
	id := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	scorer := &retryTestScorer{
		failuresLeft: map[uuid.UUID]int{id: 1},
		calls:        make(map[uuid.UUID]int),
	}
	if failed := scoreDeepNodes(context.Background(), scorer, []uuid.UUID{id}, "example"); len(failed) != 0 {
		t.Fatalf("failed IDs = %v, want none", failed)
	}
	if scorer.calls[id] != 2 {
		t.Fatalf("score calls = %d, want 2", scorer.calls[id])
	}
}

func TestScoreDeepNodesRecordsTwoFailures(t *testing.T) {
	id := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	scorer := &retryTestScorer{
		failuresLeft: map[uuid.UUID]int{id: 2},
		calls:        make(map[uuid.UUID]int),
	}
	failed := scoreDeepNodes(context.Background(), scorer, []uuid.UUID{id}, "example")
	if len(failed) != 1 || failed[0] != id {
		t.Fatalf("failed IDs = %v, want [%s]", failed, id)
	}
	if scorer.calls[id] != 2 {
		t.Fatalf("score calls = %d, want 2", scorer.calls[id])
	}
}

func TestRetryFailedScoreIDsClearsOnSuccess(t *testing.T) {
	id := uuid.MustParse("00000000-0000-0000-0000-000000000003")
	scorer := &retryTestScorer{
		failuresLeft: make(map[uuid.UUID]int),
		calls:        make(map[uuid.UUID]int),
	}
	remaining := retryFailedScoreIDs(context.Background(), scorer, "example", id.String(), nil)
	if remaining != "" {
		t.Fatalf("remaining failed IDs = %q, want empty", remaining)
	}
	if scorer.calls[id] != 1 {
		t.Fatalf("score calls = %d, want 1", scorer.calls[id])
	}
}
