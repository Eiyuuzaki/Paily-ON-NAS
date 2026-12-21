package handler

import (
	"net/http"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/gin-gonic/gin"
)

// PipelineHealth is admin-only. It does not render subscriptions, start probes,
// or confuse a database outage with an idle system. /health stays a liveness probe.
func (s *Server) PipelineHealth(c *gin.Context) {
	var row struct {
		LastFetch     *time.Time `json:"last_fetch_success"`
		LastCheck     *time.Time `json:"last_check_commit"`
		LastProcessed *time.Time `json:"last_processed"`
		Unfinished    int64      `json:"unfinished_rounds"`
		OldestWork    *time.Time `json:"oldest_unfinished"`
		UrgentReady   int64      `json:"urgent_ready"`
		UrgentLeased  int64      `json:"urgent_leased"`
		OldestUrgent  *time.Time `json:"oldest_urgent"`
	}
	// F1-4: bind "now" from Go (now() is PostgreSQL-only); FILTER is
	// supported by SQLite >= 3.30.
	now := time.Now().UTC()
	err := s.stats.db.WithContext(c.Request.Context()).Raw(`SELECT
  (SELECT max(fetched_at) FROM source_fetch_histories WHERE success) AS last_fetch,
  (SELECT max(completed_at) FROM checker_runs) AS last_check,
  (SELECT max(finished_at) FROM check_works) AS last_processed,
  (SELECT count(*) FROM check_works WHERE finished_at IS NULL) AS unfinished,
  (SELECT min(created_at) FROM check_works WHERE finished_at IS NULL) AS oldest_work,
  count(*) FILTER (WHERE lease_until IS NULL OR lease_until <= ?) AS urgent_ready,
  count(*) FILTER (WHERE run_id IS NOT NULL AND lease_until > ?) AS urgent_leased,
  min(created_at) AS oldest_urgent FROM urgent_checks`, now, now).Scan(&row).Error
	if err != nil {
		response.InternalError(c, "failed to read pipeline state")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"as_of": time.Now().UTC(), "activity": row, "cache": s.aliveCache.Status()})
}
