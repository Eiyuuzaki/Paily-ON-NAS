package handler

import (
	"net/http"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// StatsHandler returns aggregate statistics for the admin dashboard.
type StatsHandler struct {
	db *gorm.DB
}

func (h *StatsHandler) Get(c *gin.Context) {
	var s struct {
		TotalNodes   int64 `gorm:"column:total_nodes"`
		AliveNodes   int64 `gorm:"column:alive_nodes"`
		TotalSources int64 `gorm:"column:total_sources"`
		DeadSources  int64 `gorm:"column:dead_sources"`
	}
	// One statement, bound to the request context: the four counts used to be
	// four separate queries (and none carried the request ctx) (P1-G).
	// archived_at is not a gorm.DeletedAt, so GORM does not filter it: the
	// model keeps retired rows on purpose so the unique hash index keeps
	// blocking re-ingestion — the counts filter it explicitly.
	if err := h.db.WithContext(c.Request.Context()).Raw(`
		SELECT
		  (SELECT count(*) FROM nodes WHERE archived_at IS NULL) AS total_nodes,
		  (SELECT count(*) FROM nodes WHERE archived_at IS NULL AND alive = true) AS alive_nodes,
		  (SELECT count(*) FROM sources) AS total_sources,
		  (SELECT count(*) FROM sources WHERE status = 'dead') AS dead_sources
	`).Scan(&s).Error; err != nil {
		response.InternalError(c, "failed to count nodes and sources")
		return
	}

	c.JSON(http.StatusOK, api.StatsResponse{
		TotalNodes:   int(s.TotalNodes),
		AliveNodes:   int(s.AliveNodes),
		TotalSources: int(s.TotalSources),
		DeadSources:  int(s.DeadSources),
	})
}
