package model

import (
	"time"

	"github.com/google/uuid"
)

// SourceTrafficStat records aggregated traffic for a source,
// collected from the mihomo external-controller API.
//
// Traffic is attributed to a source by matching node names in the
// subscription output against nodes in the nodes table, then
// aggregating by source_id via the node_sources join table.
//
// 这张表只存「最新一次快照」，每轮轮询会 Delete + Create 覆写。
// 它的 Upload/Download 是最近一个轮询周期的增量：本轮 mihomo 计数器 - 上轮。
// 不是自 mihomo 启动以来的累计值；mihomo 重启导致计数器回退的那一轮不入库。
//
// 订阅用量日账 SourceTrafficDaily 独立于此快照。
type SourceTrafficStat struct {
	ID         uint      `gorm:"primaryKey;autoIncrement"`
	SourceID   uuid.UUID `gorm:"type:uuid;not null;index"`
	Upload     int64     `gorm:"not null;default:0"` // 最近一个轮询周期的上传字节
	Download   int64     `gorm:"not null;default:0"` // 最近一个轮询周期的下载字节
	RecordedAt time.Time `gorm:"not null"`
}

// SourceTrafficDaily stores per-source traffic deltas grouped by local date.
//
// 来源上报累计用量，由 UpdateUsage 计算增量并记入抓取当天。
type SourceTrafficDaily struct {
	ID       uint      `gorm:"primaryKey;autoIncrement"`
	SourceID uuid.UUID `gorm:"type:uuid;not null;uniqueIndex:idx_std_source_date"`
	// Day 存本地时区的日期（YYYY-MM-DD），按天聚合用。
	Day       time.Time `gorm:"type:date;not null;uniqueIndex:idx_std_source_date"`
	Upload    int64     `gorm:"not null;default:0"`
	Download  int64     `gorm:"not null;default:0"`
	UpdatedAt time.Time `gorm:"not null"`
}

// TableName 固定表名。
// 不指定的话 GORM 会把 Daily 复数化成语义通顺但难记的
// source_traffic_dailies，和手写 SQL 里的 source_traffic_daily 对不上。
func (SourceTrafficDaily) TableName() string {
	return "source_traffic_daily"
}
