package model

import (
	"time"

	"github.com/google/uuid"
)

// FetchInbox is the durable inbox for accepted fetch-result batches: the HTTP
// handler stores one row per result before answering 200, and a background
// worker consumes it. A crash or restart after the answer loses nothing —
// the row is still there (round 4 P0-4 / F02).
type FetchInbox struct {
	ID        uuid.UUID `gorm:"type:uuid;primaryKey"`
	CreatedAt time.Time `gorm:"not null;index"`
	// SourceID and QueuePosition preserve per-source admission order. Rows
	// admitted before these columns existed have NULL SourceID and position 0;
	// the worker drains that legacy prefix before ordered rows.
	SourceID      *uuid.UUID `gorm:"type:uuid;index"`
	QueuePosition int64      `gorm:"not null;default:0;index"`
	Payload       []byte     `gorm:"not null"`
	// ContentHash is the source content version captured at admission;
	// usage reports from a superseded subscription are discarded (A5).
	ContentHash string `gorm:"not null;default:''"`
	// AdmissionJSON persists the ingress-gate decision for this row
	// ({"admitted":[hash,...]}) before the first node write, so a
	// retry reuses the same admission set instead of re-rolling the
	// per-source new-node quota (A8). NULL means undecided.
	AdmissionJSON *string `gorm:"type:text"`
	// DedupeKey is unique. It is kept after successful processing as a
	// time-bounded tombstone so whole-batch retries do not double-ingest;
	// it is cleared on terminal failure or invalid payload, and retired
	// by admission once older than the tombstone window. Processed rows
	// are deleted after the 7-day processed retention.
	DedupeKey     *string    `gorm:"uniqueIndex"`
	Attempts      int        `gorm:"not null;default:0"`
	LastError     string     `gorm:"not null;default:''"`
	NextAttemptAt time.Time  `gorm:"not null;index"`
	ProcessedAt   *time.Time `gorm:"index"`
	// ProcessingOwner fences completion and retry writes to the worker that
	// currently holds the claim; ProcessingUntil lets another instance take
	// over after a crash. Both are released when processing finishes or backs
	// off. Migrated by the existing FetchInbox AutoMigrate entry.
	ProcessingOwner string     `gorm:"type:varchar(64);not null;default:''"`
	ProcessingUntil *time.Time `gorm:"index"`
}

func (FetchInbox) TableName() string { return "fetch_inbox" }
