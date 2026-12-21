package model

import (
	"time"

	"github.com/google/uuid"
)

// UrgentCheck stays in the queue until the owning run commits an observation.
//
// Version is the request counter for the row: Enqueue bumps it when the node
// is re-requested while a lease is active, Claim stamps the version it leased
// into ClaimedVersion, and Acknowledge deletes only rows whose version still
// matches — a re-request made during the lease survives the old run's
// acknowledgement and is measured by the next claim (round 3 finding M1).
type UrgentCheck struct {
	NodeID         uuid.UUID  `gorm:"type:uuid;primaryKey"`
	CreatedAt      time.Time  `gorm:"not null;index"`
	RunID          *uuid.UUID `gorm:"type:uuid;index"`
	CheckerTag     string     `gorm:"not null;default:''"`
	LeaseUntil     *time.Time `gorm:"index"`
	Version        int        `gorm:"not null;default:0"`
	ClaimedVersion int        `gorm:"not null;default:0"`
}

// CheckWork is the transactional outbox. Old checker_runs predate the outbox
// and must not all be replayed on upgrade. Payload is cleared after successful
// completion. Dead-lettered payloads are retained for forensic inspection.
type CheckWork struct {
	RunID       uuid.UUID `gorm:"type:uuid;primaryKey"`
	CreatedAt   time.Time `gorm:"not null;index"`
	Payload     []byte
	BreakerDone bool `gorm:"not null;default:false"`
	// ScoringDone checkpoints scoring so a later-stage failure does not replay
	// the score updates (audit B2-M2).
	ScoringDone bool `gorm:"not null;default:false"`
	// ScoringFailedIDs records node scores that failed after an immediate retry,
	// so a later checker scoring stage can retry them.
	ScoringFailedIDs string     `gorm:"not null;default:''"`
	FinishedAt       *time.Time `gorm:"index"`
	// Attempts counts failed processing attempts. At the cap the row is
	// dead-lettered with finished_at and dead_lettered_at set so the queue
	// proceeds. Payload, attempts, and last_error stay available for forensics
	// and manual revival by clearing finished_at, dead_lettered_at, and attempts.
	Attempts       int        `gorm:"not null;default:0"`
	LastError      string     `gorm:"not null;default:''"`
	DeadLetteredAt *time.Time `gorm:"index"`
}
