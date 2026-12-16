package scoring

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestParameterReadFailureCannotReplaceStoredScore(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{SQL: "configs", Err: dbtest.ErrRead}, dbtest.Step{SQL: "configs", Err: dbtest.ErrRead})
	svc := NewService(db)
	svc.params.alpha = 0.25
	if err := svc.ComputeAndUpdateTagScore(context.Background(), uuid.New(), "test"); !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("query error not preserved: %v", err)
	}
	if svc.params.alpha != 0.25 || svc.paramsExpireAt.After(time.Now()) {
		t.Fatal("default parameters replaced last known configuration")
	}
	if _, err := svc.ExplainNode(context.Background(), uuid.New(), "test"); !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("failed to retry parameters after error: %v", err)
	}
}
