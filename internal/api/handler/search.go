package handler

import (
	"context"
	"errors"
	"net/http"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/Eiyuuzaki/paily-on-nas/internal/paging"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// SearchHandler implements node/source search and source→nodes listing.
type SearchHandler struct {
	db *gorm.DB
}

// NodeSearch handles POST /api/v1/nodes/search.
// Evaluates the expr-lang expression in-memory against all nodes and returns
// a paginated result.
func (h *SearchHandler) NodeSearch(c *gin.Context) {
	var req api.NodeSearchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}

	page, limit := 1, 20
	if req.Page != nil && *req.Page > 0 {
		page = *req.Page
	}
	if req.Limit != nil && *req.Limit > 0 {
		limit = *req.Limit
		if limit > 200 {
			limit = 200
		}
	}

	var nodes []model.Node
	// Only the columns the filter can address are read. raw is needed for
	// RawConfig parity with distribution; unrelated columns stay out.
	// Retired nodes are kept as rows so their hash keeps blocking re-ingestion;
	// without the archived_at condition they stay searchable and stay counted.
	if err := h.db.WithContext(c.Request.Context()).
		Select("id, server, protocol, password, hash, region, region_source, alive, score, raw").
		Where("archived_at IS NULL").
		Order("id ASC"). // stable pagination order (audit 7-3)
		Find(&nodes).Error; err != nil {
		response.InternalError(c, "failed to query nodes")
		return
	}

	var matched []model.Node
	if req.Expr == nil || *req.Expr == "" {
		matched = nodes
	} else {
		// Compile first: an empty pool would otherwise accept a broken
		// expression, and the auxiliary maps are only needed when an
		// expression actually reads them (audit 7-5).
		if err := filter.ValidateBool(*req.Expr, filter.NodeFilterEnv{}); err != nil {
			response.BadRequest(c, "filter expression error: "+err.Error())
			return
		}
		streamMap, sourceMap, latencyMap, err := loadNodeMaps(c.Request.Context(), h.db)
		if err != nil {
			// Empty maps would make every Latency/Streaming/SourceIDs expression
			// match nothing, which the caller could not tell from an empty result.
			log.Warn().Err(err).Msg("search: failed to load node filter maps")
			response.InternalError(c, "failed to load node filter data")
			return
		}
		sources, err := loadFilterSources(c.Request.Context(), h.db)
		if err != nil {
			log.Warn().Err(err).Msg("search: failed to load node filter sources")
			response.InternalError(c, "failed to load node filter data")
			return
		}
		for _, n := range nodes {
			// A disconnected client must not keep the whole pool evaluated:
			// check the request context between rows (audit M32 residual).
			if c.Request.Context().Err() != nil {
				return
			}
			nid := n.ID.String()
			lat, hasLatency := latencyMap[nid]
			env := handlerNodeEnv(n, sourceMap[nid], sources, lat, hasLatency, streamMap[nid])
			ok, err := filter.EvalBool(*req.Expr, env)
			if err != nil {
				response.BadRequest(c, "filter expression error: "+err.Error())
				return
			}
			if ok {
				matched = append(matched, n)
			}
		}
	}

	total := int64(len(matched))
	start, end := pageBounds(page, limit, len(matched))
	page_ := matched[start:end]

	pageIDs := make([]uuid.UUID, len(page_))
	for i, n := range page_ {
		pageIDs[i] = n.ID
	}
	initChecks, deepChecks, nodeSrcs, err := loadNodeBatches(c.Request.Context(), h.db, pageIDs)
	if err != nil {
		response.InternalError(c, "failed to load node check details")
		return
	}

	data := make([]api.NodeSummary, len(page_))
	for i := range page_ {
		data[i] = nodeToSummary(&page_[i], initChecks[page_[i].ID], deepChecks[page_[i].ID], nodeSrcs[page_[i].ID])
	}

	c.JSON(http.StatusOK, api.NodeListResponse{
		Data:       data,
		Pagination: api.PaginationInfo{Page: page, Limit: limit, Total: total, TotalPages: totalPages(total, limit)},
	})
}

// SourceSearch handles POST /api/v1/sources/search.
func (h *SearchHandler) SourceSearch(c *gin.Context) {
	var req api.SourceSearchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}

	page, limit := 1, 20
	if req.Page != nil && *req.Page > 0 {
		page = *req.Page
	}
	if req.Limit != nil && *req.Limit > 0 {
		limit = *req.Limit
		if limit > 200 {
			limit = 200
		}
	}

	var sources []model.Source
	if err := h.db.WithContext(c.Request.Context()).Order("id ASC").Find(&sources).Error; err != nil {
		response.InternalError(c, "failed to query sources")
		return
	}

	var matched []model.Source
	if req.Expr == nil || *req.Expr == "" {
		matched = sources
	} else {
		if err := filter.ValidateBool(*req.Expr, filter.SourceFilterEnv{}); err != nil {
			response.BadRequest(c, "filter expression error: "+err.Error())
			return
		}
		for _, s := range sources {
			if c.Request.Context().Err() != nil {
				return
			}
			env := filter.SourceFilterEnv{
				ID:         s.ID.String(),
				Identifier: s.Identifier,
				Info:       s.Info,
				Status:     s.Status,
				Type:       s.Type,
				Origin:     s.Origin,
			}
			ok, err := filter.EvalBool(*req.Expr, env)
			if err != nil {
				response.BadRequest(c, "filter expression error: "+err.Error())
				return
			}
			if ok {
				matched = append(matched, s)
			}
		}
	}

	total := int64(len(matched))
	start, end := pageBounds(page, limit, len(matched))
	page_ := matched[start:end]

	data := make([]api.SourceSummary, len(page_))
	for i, s := range page_ {
		// expr 搜索只按表达式筛源，不做节点统计。
		data[i] = sourceToSummary(&s, nil, nil)
	}

	c.JSON(http.StatusOK, api.SourceListResponse{
		Data:       data,
		Pagination: api.PaginationInfo{Page: page, Limit: limit, Total: total, TotalPages: totalPages(total, limit)},
	})
}

// SourceGetNodes handles GET /api/v1/sources/{id}/nodes.
func (h *SearchHandler) SourceGetNodes(c *gin.Context, id openapi_types.UUID, params api.SourceGetNodesParams) {
	page, limit := 1, paging.DefaultLimit
	if params.Page != nil {
		page = *params.Page
	}
	if params.Limit != nil {
		limit = *params.Limit
	}
	// Clamp through the shared helper: page comes straight from the request, and
	// a large enough value makes (page-1)*limit overflow into a negative OFFSET.
	page, limit = paging.Normalise(page, limit)

	sourceID := uuid.UUID(id)
	if err := h.db.WithContext(c.Request.Context()).
		Select("id").First(&model.Source{}, "id = ?", sourceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "source not found")
		} else {
			response.InternalError(c, "failed to read source")
		}
		return
	}
	// Retired nodes stay in the table only so their hash keeps blocking
	// re-ingestion. Counting or listing them here would disagree with NodeSearch,
	// which excludes them for that reason.
	var total int64
	if err := h.db.WithContext(c.Request.Context()).
		Model(&model.Node{}).
		Joins("JOIN node_sources ON node_sources.node_id = nodes.id").
		Where("node_sources.source_id = ?", sourceID).
		Where("archived_at IS NULL").
		Count(&total).Error; err != nil {
		log.Warn().Err(err).Msg("search: source node count failed")
		response.InternalError(c, "failed to count source nodes")
		return
	}

	var nodes []model.Node
	start, end := pageBounds(page, limit, int(total))
	if err := h.db.WithContext(c.Request.Context()).
		Joins("JOIN node_sources ON node_sources.node_id = nodes.id").
		Where("node_sources.source_id = ?", sourceID).
		Where("archived_at IS NULL").
		Order("nodes.created_at DESC, nodes.id DESC").
		Offset(start).Limit(end - start).
		Find(&nodes).Error; err != nil {
		response.InternalError(c, "failed to query nodes")
		return
	}

	data := make([]api.NodeSummary, len(nodes))
	for i := range nodes {
		n := &nodes[i]
		data[i] = api.NodeSummary{
			Id:       openapi_types.UUID(n.ID),
			Hash:     n.Hash,
			Server:   n.Server,
			Protocol: n.Protocol,
			Region:   n.Region,
			Score:    n.Score,
			Alive:    n.Alive,
		}
		if n.RegionSource != "" {
			data[i].RegionSource = &n.RegionSource
		}
	}

	c.JSON(http.StatusOK, api.NodeListResponse{
		Data:       data,
		Pagination: api.PaginationInfo{Page: page, Limit: limit, Total: total, TotalPages: totalPages(total, limit)},
	})
}

// loadNodeMaps returns streaming, source ID and initial-latency maps keyed by node UUID string.
// A non-nil error means the maps are unusable: filters must not run against
// partial ones, which would look like "no matching nodes".
func loadNodeMaps(ctx context.Context, db *gorm.DB) (streamMap map[string]string, sourceMap map[string][]string, latencyMap map[string]int, err error) {
	streamMap = make(map[string]string)
	sourceMap = make(map[string][]string)
	latencyMap = make(map[string]int)

	// Latest deep check per node.
	//
	// GROUP BY aggregate + JOIN, not
	//   WHERE checked_at = (SELECT MAX(...) WHERE node_id = ...)
	// The correlated form recomputes the maximum once per row; on the 650k-row
	// check tables this project measured 5.9s, against ~150ms for the aggregate
	// form (same note as filter.go, which already uses it). "Latest" means
	// checked_at DESC, id DESC — the same definition the node list/detail
	// batches use; MAX(id) alone disagreed whenever id order and checked_at
	// order diverged (audit 7-6).
	type streamRow struct {
		NodeID          uuid.UUID `gorm:"column:node_id"`
		StreamingResult string    `gorm:"column:streaming_result"`
	}
	var rows []streamRow
	if err := db.WithContext(ctx).Model(&model.NodeDeepCheck{}).
		Select("dc.node_id, dc.streaming_result").
		Joins(`INNER JOIN (
			SELECT id
			FROM (
				SELECT id,
					ROW_NUMBER() OVER (
						PARTITION BY node_id
						ORDER BY checked_at DESC, id DESC
					) AS rn
				FROM node_deep_checks
			) ranked
			WHERE rn = 1
		) t ON dc.id = t.id`).
		Table("node_deep_checks dc").
		Scan(&rows).Error; err != nil {
		return nil, nil, nil, err
	}
	for _, r := range rows {
		streamMap[r.NodeID.String()] = r.StreamingResult
	}

	type latRow struct {
		NodeID    uuid.UUID `gorm:"column:node_id"`
		LatencyMs int       `gorm:"column:latency_ms"`
	}
	var latRows []latRow
	if err := db.WithContext(ctx).Model(&model.NodeInitialCheck{}).
		Select("ic.node_id, ic.latency_ms").
		Joins(`INNER JOIN (
			SELECT id
			FROM (
				SELECT id,
					ROW_NUMBER() OVER (
						PARTITION BY node_id
						ORDER BY checked_at DESC, id DESC
					) AS rn
				FROM node_initial_checks
			) ranked
			WHERE rn = 1
		) t ON ic.id = t.id`).
		Table("node_initial_checks ic").
		Scan(&latRows).Error; err != nil {
		return nil, nil, nil, err
	}
	for _, r := range latRows {
		latencyMap[r.NodeID.String()] = r.LatencyMs
	}

	var mappings []model.NodeSource
	if err := db.WithContext(ctx).Select("node_id, source_id").Find(&mappings).Error; err != nil {
		return nil, nil, nil, err
	}
	for _, m := range mappings {
		nid := m.NodeID.String()
		sourceMap[nid] = append(sourceMap[nid], m.SourceID.String())
	}
	return streamMap, sourceMap, latencyMap, nil
}

// nodeFilterSourceRow keeps the source read limited to expression inputs.
type nodeFilterSourceRow struct {
	ID         string
	Type       string
	Identifier string
	Info       string
	Status     string
	Content    string
	Priority   int
}

// loadFilterSources fails rather than turning a source expression into a
// confident empty result. Callers must not evaluate with a partial index:
// an empty Sources list is exactly how preview/search used to disagree with
// distribution (A-02).
func loadFilterSources(ctx context.Context, db *gorm.DB) (map[string]filter.SourceData, error) {
	var rows []nodeFilterSourceRow
	if err := db.WithContext(ctx).Model(&model.Source{}).
		Select("id, type, identifier, info, status, content, priority").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return indexNodeFilterSources(rows), nil
}

func indexNodeFilterSources(rows []nodeFilterSourceRow) map[string]filter.SourceData {
	out := make(map[string]filter.SourceData, len(rows))
	for _, s := range rows {
		out[s.ID] = filter.SourceData{
			ID:         s.ID,
			Type:       s.Type,
			Identifier: s.Identifier,
			Info:       s.Info,
			Status:     s.Status,
			Content:    s.Content,
			Priority:   s.Priority,
		}
	}
	return out
}

// sourceDataForIDs preserves mapping order; missing source rows do not invent
// source details, but their IDs remain available through SourceIDs.
func sourceDataForIDs(ids []string, sources map[string]filter.SourceData) []filter.SourceData {
	var out []filter.SourceData
	for _, id := range ids {
		if s, ok := sources[id]; ok {
			out = append(out, s)
		}
	}
	return out
}

// handlerNodeEnv builds the expression environment for preview/search through
// the same constructor distribution uses, so one expression means one thing
// on every path (A-02). Score is the global nodes.score: preview/search have
// no checker tag in scope, while rebuild evaluates per tag.
func handlerNodeEnv(n model.Node, sourceIDs []string, sources map[string]filter.SourceData, latency int, hasLatency bool, streamingRaw string) filter.NodeFilterEnv {
	srcs := sourceDataForIDs(sourceIDs, sources)
	return filter.NewNodeEnv(filter.NodeEnvInputs{
		Server:         n.Server,
		Protocol:       n.Protocol,
		Password:       n.Password,
		Hash:           n.Hash,
		Region:         n.Region,
		Alive:          n.Alive,
		Score:          n.Score,
		Latency:        latency,
		HasLatency:     hasLatency,
		SourceIDs:      sourceIDs,
		Sources:        filter.BuildSourceInfos(srcs),
		SourcePriority: filter.MaxSourcePriority(srcs),
		RawConfig:      parseNodeRaw(n.Raw),
		Streaming:      decodeStreamingMap(streamingRaw),
	})
}

// pageBounds returns the slice range for a page, clamped so it can never go
// negative or past the end.
//
// The previous arithmetic computed (page-1)*limit directly. page comes straight
// from the request, and a value large enough overflows the multiplication into a
// negative number; the following bounds checks all compare against
// len(matched), which a negative start passes, and the slice then panics.
func pageBounds(page, limit, total int) (int, int) {
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 1
	}
	if total < 0 {
		total = 0
	}
	// Divide before multiplying: (page-1)*limit in int64 still wraps for a
	// page near 2^63/limit, and a wrapped small positive start would serve a
	// real page for an absurd request (audit 7-4).
	if int64(page-1) > int64(total)/int64(limit) {
		return total, total
	}
	start64 := int64(page-1) * int64(limit)
	if start64 < 0 || start64 >= int64(total) {
		return total, total
	}
	end64 := start64 + int64(limit)
	if end64 > int64(total) {
		end64 = int64(total)
	}
	return int(start64), int(end64)
}
