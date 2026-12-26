package fetcher

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
)

// NodeUpsertPort persists nodes received from a fetch result. The
// content hash is the source content version captured at admission; a
// superseded version must write nothing (F01).
type NodeUpsertPort interface {
	UpsertFromFetchResultVersioned(ctx context.Context, sourceID, inboxID uuid.UUID, success bool, nodes []json.RawMessage, contentHash string) error
}

// NoopUpsert discards fetch-result nodes.
type NoopUpsert struct{}

func (NoopUpsert) UpsertFromFetchResultVersioned(_ context.Context, _ uuid.UUID, _ uuid.UUID, _ bool, _ []json.RawMessage, _ string) error {
	return nil
}
