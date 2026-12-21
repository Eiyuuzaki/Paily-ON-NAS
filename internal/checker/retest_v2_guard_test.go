package checker

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestUrgentRoundSkipsOrdinaryRetestConsumption(t *testing.T) {
	// A zero Handler has no DB. Urgent consumption must return before DB access.
	var h Handler
	h.consumeRoundRetest(context.Background(), "edge", true, uuid.New(), []uuid.UUID{uuid.New()})
}
