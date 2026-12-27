package main

import (
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"net/http"
	"sort"
	"time"
)

// All ranges read subscription usage deltas. The optional mihomo reporter
// writes a separate last-interval snapshot, never the daily ledger.
func trafficStats(database *gorm.DB, configured bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		type trafficItem struct {
			SourceID      string `json:"source_id"`
			Identifier    string `json:"identifier"`
			Priority      *int   `json:"priority"`
			SourceDeleted bool   `json:"source_deleted"`
			Upload        int64  `json:"upload"`
			Download      int64  `json:"download"`
			RecordedAt    string `json:"recorded_at"`
		}

		rng := c.DefaultQuery("range", "all")
		now := time.Now()
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

		// 计算起始日期；all 为 nil 表示不加时间条件。
		var since *time.Time
		switch rng {
		case "day":
			since = &today
		case "week":
			d := today.AddDate(0, 0, -6)
			since = &d
		case "month":
			d := today.AddDate(0, 0, -29)
			since = &d
		case "all":
			since = nil
		default:
			// 未知值按 all 处理，避免 400 打断前端。
			rng = "all"
			since = nil
		}

		type aggRow struct {
			SourceID uuid.UUID `gorm:"column:source_id"`
			Upload   int64     `gorm:"column:upload"`
			Download int64     `gorm:"column:download"`
		}
		var rows []aggRow

		q := database.WithContext(c.Request.Context()).Table("source_traffic_daily").
			Select("source_id, SUM(upload) AS upload, SUM(download) AS download").
			Group("source_id")
		if since != nil {
			q = q.Where("day >= ?", *since)
		}
		if err := q.Scan(&rows).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "query failed"})
			return
		}

		perSource := make(map[uuid.UUID]*trafficItem, len(rows))
		for _, r := range rows {
			perSource[r.SourceID] = &trafficItem{
				SourceID:   r.SourceID.String(),
				Upload:     r.Upload,
				Download:   r.Download,
				RecordedAt: now.Format(time.RFC3339),
			}
		}
		recordedAt := now.Format(time.RFC3339)

		// 补齐来源信息（identifier / priority），并丢掉没有流量的条目。
		items := make([]trafficItem, 0, len(perSource))
		var totalUp, totalDown int64
		if len(perSource) > 0 {
			ids := make([]uuid.UUID, 0, len(perSource))
			for id := range perSource {
				ids = append(ids, id)
			}
			// Chunk the IN list: range=all can carry more distinct
			// (including deleted) sources than PostgreSQL's 65535 bind
			// parameter ceiling, which failed the whole endpoint (F14).
			var sources []model.Source
			for start := 0; start < len(ids); start += 5000 {
				end := min(start+5000, len(ids))
				var batch []model.Source
				if err := database.WithContext(c.Request.Context()).Where("id IN ?", ids[start:end]).Find(&batch).Error; err != nil {
					// A failed lookup is not "all sources deleted": returning
					// blank identifiers would present a DB failure as data (9-10).
					log.Error().Err(err).Msg("traffic stats: failed to query sources")
					c.JSON(http.StatusInternalServerError, gin.H{"error": "query failed"})
					return
				}
				sources = append(sources, batch...)
			}
			srcMap := make(map[uuid.UUID]model.Source, len(sources))
			for _, s := range sources {
				srcMap[s.ID] = s
			}
			for id, it := range perSource {
				if it.Upload == 0 && it.Download == 0 {
					continue
				}
				if src, ok := srcMap[id]; ok {
					it.Identifier = src.Identifier
					it.Priority = &src.Priority
				} else {
					it.SourceDeleted = true
				}
				items = append(items, *it)
				totalUp += it.Upload
				totalDown += it.Download
			}
		}

		sort.Slice(items, func(i, j int) bool { return items[i].SourceID < items[j].SourceID })

		// Retained for older clients only.
		c.JSON(http.StatusOK, gin.H{
			"sources":           items,
			"total_upload":      totalUp,
			"total_download":    totalDown,
			"recorded_at":       recordedAt,
			"range":             rng,
			"mihomo_configured": configured,
			"metric":            "subscription_usage_delta",
		})
	}
}
