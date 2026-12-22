package source

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestAddFetchHistoryRejectsNegativeNodeCount(t *testing.T) {
	svc := &Service{}
	if err := svc.AddFetchHistory(context.Background(), uuid.New(), false, -1); err == nil {
		t.Fatal("expected negative node count to be rejected")
	}
}
