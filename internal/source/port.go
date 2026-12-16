package source

import (
	"context"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// NodeCleanupPort removes node mappings for a source.
type NodeCleanupPort interface {
	RemoveSourceMappings(ctx context.Context, sourceID uuid.UUID) error
	RemoveSourceMappingsTx(ctx context.Context, tx *gorm.DB, id uuid.UUID) error
}

// NoopCleanup leaves node mappings unchanged.
type NoopCleanup struct{}

func (NoopCleanup) RemoveSourceMappings(_ context.Context, _ uuid.UUID) error         { return nil }
func (NoopCleanup) RemoveSourceMappingsTx(context.Context, *gorm.DB, uuid.UUID) error { return nil }
