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
	Payload   []byte    `gorm:"not null"`
	Attempts  int       `gorm:"not null;default:0"`
	LastError string    `gorm:"not null;default:''"`
	// NextAttemptAt gates retries with a growing backoff.
	NextAttemptAt time.Time  `gorm:"not null;index"`
	ProcessedAt   *time.Time `gorm:"index"`
}

func (FetchInbox) TableName() string { return "fetch_inbox" }
