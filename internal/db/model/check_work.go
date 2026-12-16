package model

import (
	"time"

	"github.com/google/uuid"
)

// UrgentCheck stays in the queue until the owning run commits an observation.
type UrgentCheck struct {
	NodeID     uuid.UUID  `gorm:"type:uuid;primaryKey"`
	CreatedAt  time.Time  `gorm:"not null;index"`
	RunID      *uuid.UUID `gorm:"type:uuid;index"`
	CheckerTag string     `gorm:"not null;default:''"`
	LeaseUntil *time.Time `gorm:"index"`
}

// CheckWork is the transactional outbox. Old checker_runs predate the outbox
// and must not all be replayed on upgrade. Payload is cleared after completion.
type CheckWork struct {
	RunID       uuid.UUID `gorm:"type:uuid;primaryKey"`
	CreatedAt   time.Time `gorm:"not null;index"`
	Payload     []byte
	BreakerDone bool       `gorm:"not null;default:false"`
	FinishedAt  *time.Time `gorm:"index"`
}
