package handler

import (
	"net/http"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"gorm.io/gorm"
)

// LogHandler implements GET /api/v1/logs/fetch and GET /api/v1/logs/check.
type LogHandler struct {
	db *gorm.DB
}

// FetchList handles GET /api/v1/logs/fetch.
func (h *LogHandler) FetchList(c *gin.Context, params api.LogFetchListParams) {
	page, limit := handlerNormalise(params.Page, params.Limit)

	// Build a fresh chain per finisher: Count rewrites the statement it
	// runs on (SELECT/ORDER BY are swapped out and restored, Dest is
	// replaced), so reusing q for Find relies on GORM restoring every
	// clause it touched.
	base := func() *gorm.DB {
		q := h.db.WithContext(c.Request.Context()).Model(&model.SourceFetchHistory{}).Order(dbtime.Latest(h.db, "fetched_at"))
		if params.SourceId != nil {
			q = q.Where("source_id = ?", uuid.UUID(*params.SourceId))
		}
		return q
	}

	var total int64
	if err := base().Count(&total).Error; err != nil {
		response.InternalError(c, "failed to count fetch logs")
		return
	}

	var rows []model.SourceFetchHistory
	if err := base().Offset((page - 1) * limit).Limit(limit).Find(&rows).Error; err != nil {
		response.InternalError(c, "failed to get fetch logs")
		return
	}

	entries := make([]api.FetchLogEntry, len(rows))
	for i, r := range rows {
		id := int64(r.ID)
		count := r.NodeCount
		sid := openapi_types.UUID(r.SourceID)
		entries[i] = api.FetchLogEntry{
			Id:        &id,
			SourceId:  &sid,
			Success:   &r.Success,
			NodeCount: &count,
			FetchedAt: &r.FetchedAt,
		}
	}

	c.JSON(http.StatusOK, api.FetchLogListResponse{
		Data:       entries,
		Pagination: paginationInfo(page, limit, total),
	})
}

// CheckList handles GET /api/v1/logs/check.
func (h *LogHandler) CheckList(c *gin.Context, params api.LogCheckListParams) {
	page, limit := handlerNormalise(params.Page, params.Limit)

	base := func() *gorm.DB {
		q := h.db.WithContext(c.Request.Context()).Model(&model.NodeInitialCheck{}).Order(dbtime.Latest(h.db, "checked_at"))
		if params.NodeId != nil {
			q = q.Where("node_id = ?", uuid.UUID(*params.NodeId))
		}
		return q
	}

	var total int64
	if err := base().Count(&total).Error; err != nil {
		response.InternalError(c, "failed to count check logs")
		return
	}

	var rows []model.NodeInitialCheck
	if err := base().Offset((page - 1) * limit).Limit(limit).Find(&rows).Error; err != nil {
		response.InternalError(c, "failed to get check logs")
		return
	}

	entries := make([]api.CheckLogEntry, len(rows))
	for i, r := range rows {
		id := int64(r.ID)
		nid := openapi_types.UUID(r.NodeID)
		entries[i] = api.CheckLogEntry{
			Id:        &id,
			NodeId:    &nid,
			LatencyMs: &r.LatencyMs,
			CheckedAt: &r.CheckedAt,
		}
	}

	c.JSON(http.StatusOK, api.CheckLogListResponse{
		Data:       entries,
		Pagination: paginationInfo(page, limit, total),
	})
}
