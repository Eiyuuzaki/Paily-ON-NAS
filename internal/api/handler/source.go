package handler

import (
	"errors"
	"net/http"
	"strings"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	sourcePkg "github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/gin-gonic/gin"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// SourceHandler handles admin source management endpoints.
type SourceHandler struct {
	svc *sourcePkg.Service
	// cache is the distribution snapshot; a deleted source must stop being
	// distributed immediately, not at the next unrelated rebuild.
	cache *cache.AliveCache
}

// Create handles POST /api/v1/sources.
// Dedup by type+content: if already exists, returns 200 with existing record.
func (h *SourceHandler) Create(c *gin.Context) {
	var req api.SourceCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}
	if !req.Type.Valid() || req.Content == "" {
		response.BadRequest(c, "invalid source type or empty content")
		return
	}
	identifier := ""
	if req.Identifier != nil {
		identifier = *req.Identifier
	}
	info := ""
	if req.Info != nil {
		info = *req.Info
	}

	src, existed, err := h.svc.Create(c.Request.Context(), string(req.Type), identifier, info, req.Content)
	if err != nil {
		response.InternalError(c, "failed to create source")
		return
	}

	// 新建的源还没有节点，存活数直接给 0；已存在的源要回真实存活数，
	// 不能永远报 0（P1-G）。
	alive := 0
	if existed {
		// A failed count must not masquerade as "no alive nodes" (reaudit
		// RA-10): the detail would contradict the list endpoint, which
		// already fails the request on the same error.
		counts, err := h.svc.AliveNodeCounts(c.Request.Context(), []openapi_types.UUID{src.ID})
		if err != nil {
			response.InternalError(c, "failed to query alive counts")
			return
		}
		alive = counts[src.ID]
	}
	detail := sourceToDetail(src, ptr(alive))
	if existed {
		c.JSON(http.StatusOK, detail)
	} else {
		c.JSON(http.StatusCreated, detail)
	}
}

// List handles GET /api/v1/sources.
func (h *SourceHandler) List(c *gin.Context, params api.SourceListParams) {
	f := sourcePkg.ListFilter{}
	if params.Type != nil {
		f.Type = string(*params.Type)
	}
	if params.Status != nil {
		f.Status = string(*params.Status)
	}
	if params.Identifier != nil {
		f.Identifier = *params.Identifier
	}
	if params.Info != nil {
		f.Info = *params.Info
	}
	if params.Page != nil {
		f.Page = *params.Page
	}
	if params.Limit != nil {
		f.Limit = *params.Limit
	}
	if params.SortBy != nil {
		f.SortBy = string(*params.SortBy)
	}
	if params.SortDir != nil {
		f.SortDir = string(*params.SortDir)
	}
	if f.Page < 1 {
		f.Page = 1
	}
	if f.Limit < 1 {
		f.Limit = 20
	}
	if f.Limit > 200 {
		f.Limit = 200
	}

	srcs, total, err := h.svc.List(c.Request.Context(), f)
	if err != nil {
		response.InternalError(c, "failed to list sources")
		return
	}

	// Batch-fetch the latest successful fetch node count for each source.
	uuidIDs := make([]openapi_types.UUID, len(srcs))
	for i := range srcs {
		uuidIDs[i] = openapi_types.UUID(srcs[i].ID)
	}
	fetchCounts, err := h.svc.LatestFetchNodeCounts(c.Request.Context(), uuidIDs)
	if err != nil {
		response.InternalError(c, "failed to query fetch counts")
		return
	}

	// 同时批量查出每个源当前存活的节点数，供列表页展示「存活 / 总数」。
	aliveCounts, err := h.svc.AliveNodeCounts(c.Request.Context(), uuidIDs)
	if err != nil {
		response.InternalError(c, "failed to query alive counts")
		return
	}

	summaries := make([]api.SourceSummary, 0, len(srcs))
	for i := range srcs {
		var cnt *int
		if n, ok := fetchCounts[openapi_types.UUID(srcs[i].ID)]; ok {
			cnt = &n
		}
		// 没有存活节点时也要给出 0，前端才能区分「确实 0」和「没有数据」。
		alive := aliveCounts[openapi_types.UUID(srcs[i].ID)]
		summaries = append(summaries, sourceToSummary(&srcs[i], cnt, &alive))
	}

	page, limit := f.Page, f.Limit
	totalPages := 0
	if limit > 0 {
		totalPages = int((total + int64(limit) - 1) / int64(limit))
	}

	c.JSON(http.StatusOK, api.SourceListResponse{
		Data: summaries,
		Pagination: api.PaginationInfo{
			Page:       page,
			Limit:      limit,
			Total:      total,
			TotalPages: totalPages,
		},
	})
}

// Get handles GET /api/v1/sources/{id}.
func (h *SourceHandler) Get(c *gin.Context, id openapi_types.UUID) {
	src, err := h.svc.Get(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "source not found")
		} else {
			response.InternalError(c, "failed to get source")
		}
		return
	}
	// 详情页同样需要存活数，单个查询即可。
	aliveCounts, err := h.svc.AliveNodeCounts(c.Request.Context(), []openapi_types.UUID{id})
	if err != nil {
		response.InternalError(c, "failed to query alive counts")
		return
	}
	alive := aliveCounts[id]
	var latest *int
	if counts, err := h.svc.LatestFetchNodeCounts(c.Request.Context(), []openapi_types.UUID{id}); err == nil {
		if n, ok := counts[id]; ok {
			latest = &n
		}
	} else {
		log.Warn().Err(err).Msg("sources: latest fetch count failed")
	}
	c.JSON(http.StatusOK, sourceToDetail(src, &alive, latest))
}

// Update handles PUT /api/v1/sources/{id}.
func (h *SourceHandler) Update(c *gin.Context, id openapi_types.UUID) {
	var req api.SourceUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}
	src, err := h.svc.Update(c.Request.Context(), id, req.Identifier, req.Info, req.Content, req.Priority)
	if err != nil {
		if errors.Is(err, sourcePkg.ErrEmptyContent) {
			response.BadRequest(c, "source content must not be empty")
		} else if errors.Is(err, sourcePkg.ErrContentConflict) {
			response.Conflict(c, "source content duplicates another source")
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "source not found")
		} else {
			response.InternalError(c, "failed to update source")
		}
		return
	}
	// A changed source changes what is distributed. Without this, the new
	// content only reaches the snapshot at the next 10-minute rebuild tick,
	// which is exactly the "distributed immediately" promise Delete keeps.
	// Triggered before the auxiliary count read: a failed count must not gate
	// the rebuild (P1-B 7-2).
	if h.cache != nil {
		h.cache.TriggerRebuild(c.Request.Context())
	}
	aliveCounts, err := h.svc.AliveNodeCounts(c.Request.Context(), []openapi_types.UUID{id})
	if err != nil {
		// Partial success: the update landed and the snapshot was triggered;
		// only the auxiliary count is missing from the response.
		log.Warn().Err(err).Msg("sources: alive count failed after update")
		c.JSON(http.StatusOK, sourceToDetail(src, nil))
		return
	}
	alive := aliveCounts[id]
	c.JSON(http.StatusOK, sourceToDetail(src, &alive))
}

// Delete handles DELETE /api/v1/sources/{id}.
func (h *SourceHandler) Delete(c *gin.Context, id openapi_types.UUID) {
	if err := h.svc.Delete(c.Request.Context(), id); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "source not found")
		} else {
			response.InternalError(c, "failed to delete source")
		}
		return
	}
	if h.cache != nil {
		h.cache.TriggerRebuild(c.Request.Context())
	}
	c.Status(http.StatusNoContent)
}

// IgnoreDead handles POST /api/v1/sources/{id}/ignore-dead.
func (h *SourceHandler) IgnoreDead(c *gin.Context, id openapi_types.UUID) {
	// Bind through a map: the generated request type's non-pointer bool
	// cannot distinguish "field absent" from false, and an empty body
	// used to silently clear the ignore flag (S7).
	var req map[string]any
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}
	ignoreDead, ok := req["ignore_dead"].(bool)
	if !ok {
		response.BadRequest(c, "ignore_dead must be present and boolean")
		return
	}
	src, err := h.svc.SetIgnoreDead(c.Request.Context(), id, ignoreDead)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "source not found")
		} else {
			response.InternalError(c, "failed to update source")
		}
		return
	}
	aliveCounts, err := h.svc.AliveNodeCounts(c.Request.Context(), []openapi_types.UUID{id})
	if err != nil {
		// Partial success, mirroring Update: the toggle already
		// committed; only the auxiliary count is missing. Returning
		// 500 here made the UI roll back its optimistic switch while
		// the DB kept the new value (audit A20).
		log.Warn().Err(err).Msg("sources: alive count failed after ignore-dead toggle")
		c.JSON(http.StatusOK, sourceToDetail(src, nil))
		return
	}
	alive := aliveCounts[id]
	c.JSON(http.StatusOK, sourceToDetail(src, &alive))
}

// ── helpers ──────────────────────────────────────────────────────────────────

// ptr returns a pointer to v. Used for the *int / *int64 response fields that
// are only meaningful when the caller actually queried them.
func ptr[T any](v T) *T { return &v }

func sourceToDetail(s *model.Source, aliveNodeCount *int, latestFetchNodeCount ...*int) api.SourceDetail {
	st := api.SourceDetailStatus(s.Status)
	tp := api.SourceDetailType(s.Type)
	p := s.Priority
	up := s.Upload
	dn := s.Download
	tt := s.Total
	ex := s.Expire
	var latest *int
	if len(latestFetchNodeCount) > 0 {
		latest = latestFetchNodeCount[0]
	}
	return api.SourceDetail{
		Id:                   openapi_types.UUID(s.ID),
		Identifier:           s.Identifier,
		Info:                 s.Info,
		Content:              &s.Content,
		Status:               st,
		Type:                 tp,
		IgnoreDead:           &s.IgnoreDead,
		CreatedAt:            &s.CreatedAt,
		UpdatedAt:            &s.UpdatedAt,
		Priority:             &p,
		Upload:               &up,
		Download:             &dn,
		Total:                &tt,
		Expire:               &ex,
		AliveNodeCount:       aliveNodeCount,
		LatestFetchNodeCount: latest,
	}
}

// sourceContentPreviewLen bounds the snippet a list row carries. The list column
// shows one line; the editor fetches the full body from /sources/{id}.
const sourceContentPreviewLen = 160

// previewSourceContent truncates content on a rune boundary and flattens
// newlines, so a multi-line node list does not become a tall table cell. The
// full body is never truncated where it is actually edited.
func previewSourceContent(content string) *string {
	if content == "" {
		return nil
	}
	// Bound the work before converting: a preview needs at most
	// previewLen runes, so cap the input at 4 bytes per rune plus
	// slack for newline pairs instead of flattening the whole body.
	limit := sourceContentPreviewLen*4 + 8
	truncated := len(content) > limit
	if truncated {
		content = content[:limit]
	}
	flat := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(content)
	runes := []rune(flat)
	if len(runes) > sourceContentPreviewLen {
		flat = string(runes[:sourceContentPreviewLen]) + "…"
	} else if truncated {
		flat = string(runes) + "…"
	}
	return &flat
}

func sourceToSummary(s *model.Source, latestFetchNodeCount *int, aliveNodeCount *int) api.SourceSummary {
	st := api.SourceSummaryStatus(s.Status)
	tp := api.SourceSummaryType(s.Type)
	p := s.Priority
	up := s.Upload
	dn := s.Download
	tt := s.Total
	ex := s.Expire
	return api.SourceSummary{
		Id:                   openapi_types.UUID(s.ID),
		Identifier:           s.Identifier,
		Info:                 s.Info,
		ContentPreview:       previewSourceContent(s.Content),
		Status:               st,
		Type:                 tp,
		IgnoreDead:           &s.IgnoreDead,
		LatestFetchNodeCount: latestFetchNodeCount,
		Priority:             &p,
		Upload:               &up,
		Download:             &dn,
		Total:                &tt,
		Expire:               &ex,
		AliveNodeCount:       aliveNodeCount,
	}
}
