package model

import "time"

// UsedRefreshToken persists a consumed refresh-token JTI until the token
// itself expires, so a restart cannot resurrect a rotated refresh token
// (R11). Rows are pruned by expiry on each refresh claim.
type UsedRefreshToken struct {
	JTI       string    `gorm:"primaryKey;size:64"`
	ExpiresAt time.Time `gorm:"not null;index"`
	CreatedAt time.Time `gorm:"not null"`
}

func (UsedRefreshToken) TableName() string { return "used_refresh_tokens" }
