package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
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

	page, limit := handlerNormalise(req.Page, req.Limit)
	ctx := c.Request.Context()
	expr := expressionValue(req.Expr)
	if expr != "" {
		if err := filter.ValidateBool(expr, filter.NodeFilterEnv{}); err != nil {
			response.BadRequest(c, "filter expression error: "+err.Error())
			return
		}
	}
	base := h.db.WithContext(ctx).Model(&model.Node{}).Where("archived_at IS NULL").Session(&gorm.Session{})
	pageIDs, total, ok := searchIDs(c, base, expr, page, limit, func(match func(uuid.UUID)) error {
		return scanNodes(ctx, h.db, expr, func(n model.Node) bool { match(n.ID); return true })
	})
	if !ok {
		return
	}
	var page_ []model.Node
	if len(pageIDs) > 0 {
		if err := base.Select(nodeSummaryColumns).Where("id IN ?", pageIDs).Order("id").Find(&page_).Error; err != nil {
			response.InternalError(c, "failed to query nodes")
			return
		}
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
		Pagination: paginationInfo(page, limit, total),
	})
}

// SourceSearch handles POST /api/v1/sources/search.
func (h *SearchHandler) SourceSearch(c *gin.Context) {
	var req api.SourceSearchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}

	page, limit := handlerNormalise(req.Page, req.Limit)
	ctx := c.Request.Context()
	expr := expressionValue(req.Expr)
	if expr != "" {
		if err := filter.ValidateBool(expr, filter.SourceFilterEnv{}); err != nil {
			response.BadRequest(c, "filter expression error: "+err.Error())
			return
		}
	}
	base := h.db.WithContext(ctx).Model(&model.Source{}).Session(&gorm.Session{})
	ids, total, ok := searchIDs(c, base, expr, page, limit, func(match func(uuid.UUID)) error {
		return scanSources(ctx, h.db, expr, func(s model.Source) bool { match(s.ID); return true })
	})
	if !ok {
		return
	}
	var rows []model.Source
	if len(ids) > 0 {
		if err := base.Where("id IN ?", ids).Order("id").Find(&rows).Error; err != nil {
			response.InternalError(c, "failed to query sources")
			return
		}
	}
	data, ok := sourceSummaries(c, source.NewService(h.db, nil), rows)
	if !ok {
		return
	}

	c.JSON(http.StatusOK, api.SourceListResponse{
		Data:       data,
		Pagination: paginationInfo(page, limit, total),
	})
}

type expressionError struct{ error }

func expressionValue(expr *string) string {
	if expr == nil {
		return ""
	}
	return *expr
}

// A literal mentioning a field may cause a redundant read. Dynamic environment
// access must conservatively load every field, even for computed keys.
func usesField(expr string, fields ...string) bool {
	if strings.Contains(expr, "$env") {
		return true
	}
	for _, name := range fields {
		if strings.Contains(expr, name) {
			return true
		}
	}
	return false
}

// searchIDs retains only the requested page. FindInBatches advances by primary
// key, keeping the same UUID order as the direct SQL pagination path.
func searchIDs(c *gin.Context, base *gorm.DB, expr string, page, limit int,
	scan func(func(uuid.UUID)) error) ([]uuid.UUID, int64, bool) {
	ids := make([]uuid.UUID, 0, limit)
	var total int64
	var err error
	if expr == "" {
		err = base.Count(&total).Error
		if err == nil && int64(page-1) <= total/int64(limit) {
			err = base.Order("id").Offset((page-1)*limit).Limit(limit).Pluck("id", &ids).Error
		}
	} else {
		err = scan(func(id uuid.UUID) {
			if total/int64(limit) == int64(page-1) {
				ids = append(ids, id)
			}
			total++
		})
	}
	if err == nil {
		return ids, total, true
	}
	var invalid expressionError
	if errors.As(err, &invalid) {
		response.BadRequest(c, "filter expression error: "+err.Error())
	} else if c.Request.Context().Err() == nil {
		log.Warn().Err(err).Msg("search: query failed")
		response.InternalError(c, "failed to query search data")
	}
	return nil, 0, false
}

// SourceGetNodes handles GET /api/v1/sources/{id}/nodes.
func (h *SearchHandler) SourceGetNodes(c *gin.Context, id openapi_types.UUID, params api.SourceGetNodesParams) {
	page, limit := handlerNormalise(params.Page, params.Limit)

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
		Pagination: paginationInfo(page, limit, total),
	})
}

// loadNodeMaps returns streaming, source ID and initial-latency maps keyed by node UUID string.
// A non-nil error means the maps are unusable: filters must not run against
// partial ones, which would look like "no matching nodes".
func loadNodeMaps(ctx context.Context, db *gorm.DB, ids []uuid.UUID, expr string) (streamMap map[string]string, sourceMap map[string][]string, latencyMap map[string]int, err error) {
	streamMap = make(map[string]string)
	sourceMap = make(map[string][]string)
	latencyMap = make(map[string]int)

	// Rank only checks belonging to this batch, with the list's tie breaker.
	if usesField(expr, "Streaming") {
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
						ORDER BY `+dbtime.Latest(db, "checked_at")+`
					) AS rn
				FROM node_deep_checks WHERE node_id IN ? AND source = 'direct'
			) ranked
			WHERE rn = 1
		) t ON dc.id = t.id`, ids).
			Table("node_deep_checks dc").
			Scan(&rows).Error; err != nil {
			return nil, nil, nil, err
		}
		for _, r := range rows {
			streamMap[r.NodeID.String()] = r.StreamingResult
		}
	}
	if usesField(expr, "Latency") {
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
						ORDER BY `+dbtime.Latest(db, "checked_at")+`
					) AS rn
				FROM node_initial_checks WHERE node_id IN ?
			) ranked
			WHERE rn = 1
		) t ON ic.id = t.id`, ids).
			Table("node_initial_checks ic").
			Scan(&latRows).Error; err != nil {
			return nil, nil, nil, err
		}
		for _, r := range latRows {
			latencyMap[r.NodeID.String()] = r.LatencyMs
		}
	}
	if usesField(expr, "Sources", "SourceIDs", "SourcePriority") {
		var mappings []model.NodeSource
		if err := db.WithContext(ctx).Select("node_id, source_id").Where("node_id IN ?", ids).Find(&mappings).Error; err != nil {
			return nil, nil, nil, err
		}
		for _, m := range mappings {
			nid := m.NodeID.String()
			sourceMap[nid] = append(sourceMap[nid], m.SourceID.String())
		}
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
func loadFilterSources(ctx context.Context, db *gorm.DB, details bool) (map[string]filter.SourceData, error) {
	var rows []nodeFilterSourceRow
	columns := "id, priority"
	if details {
		columns = "id, type, identifier, info, status, content, priority"
	}
	if err := db.WithContext(ctx).Model(&model.Source{}).
		Select(columns).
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
// on every path (A-02): region normalisation, the AI gate and the IPv6 raw
// rewrite all happen inside filter.NewNodeEnv. Streaming reads the latest
// DIRECT deep row, matching rebuild's source filter (reaudit5 M6).
// Remaining, deliberate divergence: preview/search have no checker tag in
// scope, so Score is the global nodes.score and Streaming/Latency are the
// latest across tags, while rebuild evaluates per tag; and preview/search
// include dead/stale nodes (Alive is in the env) while rebuild only caches
// alive, fresh ones. A distribute-filter preview is therefore an
// approximation for multi-tag pools — see docs/configuration-and-api.md.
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
