package model

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrStaleContentVersion marks a fetch result captured under a source
// content version that has since been superseded (F01). Such a result
// must not write history, mappings, usage, or a dead verdict against the
// current subscription; callers log and skip it.
var ErrStaleContentVersion = errors.New("fetch result content version superseded")

// ContentHashFor returns the dedup hash stored in Source.ContentHash.
func ContentHashFor(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// Source represents a proxy node source (subscribe URL or raw node text).
type Source struct {
	ID         uuid.UUID `gorm:"type:uuid;primaryKey"`
	Type       string    `gorm:"not null"` // "subscribe" | "node"
	Identifier string    // e.g. "tg:channel_abc"
	Info       string    // free-form description
	Content    string    `gorm:"not null"` // URL for subscribe, raw text for node
	// ContentHash is sha256(Content) hex. Dedup identity is (type,
	// content); content itself is too long for a Postgres unique index, so
	// the unique index rides on this hash (verify V-sources).
	ContentHash string `gorm:"not null;default:''"`
	// Observation boundary for a replacement subscription or config-only
	// import. NULL preserves the existing history of unchanged sources.
	ContentChangedAt *time.Time `json:"-"`
	Status           string     `gorm:"not null;default:active"` // "active" | "dead"
	IgnoreDead       bool       `gorm:"not null;default:false"`

	// Origin classifies where the nodes come from. Values:
	//   self-built      自己的机器/账号（最高优先）
	//   paid-airport    付费机场
	//   public-airport  公益机场
	//   free-list       免费一手维护者（根）
	//   aggregator      二次聚合他人源（枝，可能纯重复）
	//   wild            打野临时源（随时死）
	// Distribution prefixes map 1:1: [自建]/[付费]/[公益]/[一手]/[聚合]/[打野]。
	Origin string `gorm:"default:free-list"`

	// 优先级：0=公益, 1=机场/付费, 2=最高
	Priority int `gorm:"not null;default:0"`

	// 额度信息（来自订阅 HTTP 响应头的 subscription-userinfo）
	Upload   int64 `gorm:"not null;default:0"` // 累计上传字节
	Download int64 `gorm:"not null;default:0"` // 累计下载字节
	Total    int64 `gorm:"not null;default:0"` // 总量字节
	Expire   int64 `gorm:"not null;default:0"` // 到期 unix timestamp, 0=无
	// UsageEpoch is the content_hash the usage baseline belongs to.
	// A content change clears it; the first report of the new epoch
	// re-baselines without booking its cumulative counters (A5).
	UsageEpoch string `gorm:"not null;default:''"`

	CreatedAt time.Time
	UpdatedAt time.Time
}

// SourceFetchHistory records each fetch attempt for a subscribe-type source.
type SourceFetchHistory struct {
	// InboxID is set for history rows written by the durable fetch inbox.
	// Its unique index makes a replay of the same inbox row idempotent; NULL
	// keeps older callers and existing history rows compatible.
	InboxID   *uuid.UUID `gorm:"type:uuid;uniqueIndex"`
	ID        uint       `gorm:"primaryKey;autoIncrement"`
	SourceID  uuid.UUID  `gorm:"type:uuid;not null;index"`
	Success   bool       `gorm:"not null"`
	NodeCount int        `gorm:"not null;default:0"`
	FetchedAt time.Time  `gorm:"not null"`
}

// originRankTable orders source origins from most to least authoritative. A node
// published by several sources is attributed to its best one, so a paid-airport
// node republished by an aggregator stays "paid-airport".
var originRankTable = map[string]int{
	"self-built": 6, "paid-airport": 5, "public-airport": 4,
	"free-list": 3, "aggregator": 2, "wild": 1,
}

// OriginRank returns the authority rank of origin; unknown values rank 0.
func OriginRank(origin string) int { return originRankTable[origin] }
