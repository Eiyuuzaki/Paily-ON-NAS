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
	// DedupeKey is unique while an item is pending. It is cleared when the
	// item is processed, so retries of the same request are skipped while a
	// later independent fetch with identical content can be accepted.
	DedupeKey     *string    `gorm:"uniqueIndex"`
	Attempts      int        `gorm:"not null;default:0"`
	LastError     string     `gorm:"not null;default:''"`
	NextAttemptAt time.Time  `gorm:"not null;index"`
	ProcessedAt   *time.Time `gorm:"index"`
}

func (FetchInbox) TableName() string { return "fetch_inbox" }
