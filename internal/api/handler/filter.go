package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"

	"github.com/rs/zerolog/log"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// errPreviewExpr marks a runtime expression failure (as opposed to a data
// load failure): the former is the caller's 400, the latter a 500 whose
// underlying text must not leak (audit 6-15 / reaudit RA-14).
var errPreviewExpr = errors.New("filter expression error")

// FilterHandler implements the filter preview endpoint.
type FilterHandler struct {
	db *gorm.DB
}

// Preview handles POST /api/v1/filter/preview.
// It evaluates the given expression against all nodes or sources (up to 100 results).
func (h *FilterHandler) Preview(c *gin.Context) {
	var req api.FilterPreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}
	if req.Expr == "" {
		response.BadRequest(c, "expr is required")
		return
	}
	if !req.Target.Valid() {
		response.BadRequest(c, "target must be 'node' or 'source'")
		return
	}

	const maxPreview = 100

	// Compile the expression before looking at data: an empty dataset would
	// otherwise accept any syntax error (P1-G).
	var validateEnv any = filter.NodeFilterEnv{}
	if req.Target == api.FilterPreviewRequestTargetSource {
		validateEnv = filter.SourceFilterEnv{}
	}
	if err := filter.ValidateBool(req.Expr, validateEnv); err != nil {
		response.BadRequest(c, "filter expression error: "+err.Error())
		return
	}

	switch req.Target {
	case api.FilterPreviewRequestTargetNode:
		nodes, err := previewNodes(c.Request.Context(), h.db, req.Expr, maxPreview+1)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				// Client disconnected; writing a 500 only pollutes logs and the response.
				return
			}
			if errors.Is(err, errPreviewExpr) {
				response.BadRequest(c, err.Error())
				return
			}
			// A load failure is a server-side fault, not a bad expression: do
			// not echo the underlying error text (P1-G).
			response.InternalError(c, "failed to load filter preview data")
			return
		}
		truncated := len(nodes) > maxPreview
		if truncated {
			nodes = nodes[:maxPreview]
		}
		summaries := make([]api.NodeSummary, len(nodes))
		for i := range nodes {
			n := &nodes[i]
			summaries[i] = api.NodeSummary{
				Id:       n.ID,
				Hash:     n.Hash,
				Server:   n.Server,
				Protocol: n.Protocol,
				Region:   n.Region,
				Score:    n.Score,
				Alive:    n.Alive,
			}
			if n.RegionSource != "" {
				summaries[i].RegionSource = &n.RegionSource
			}
		}
		c.JSON(http.StatusOK, struct {
			api.FilterPreviewResponse
			Truncated bool `json:"truncated"`
		}{FilterPreviewResponse: api.FilterPreviewResponse{Nodes: &summaries}, Truncated: truncated})

	case api.FilterPreviewRequestTargetSource:
		sources, err := previewSources(c.Request.Context(), h.db, req.Expr, maxPreview+1)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			if errors.Is(err, errPreviewExpr) {
				response.BadRequest(c, err.Error())
				return
			}
			response.InternalError(c, "failed to load filter preview data")
			return
		}
		truncated := len(sources) > maxPreview
		if truncated {
			sources = sources[:maxPreview]
		}
		summaries := make([]api.SourceSummary, len(sources))
		for i, s := range sources {
			// 预览接口只做匹配测试，不做节点统计。
			summaries[i] = sourceToSummary(&s, nil, nil)
		}
		c.JSON(http.StatusOK, struct {
			api.FilterPreviewResponse
			Truncated bool `json:"truncated"`
		}{FilterPreviewResponse: api.FilterPreviewResponse{Sources: &summaries}, Truncated: truncated})
	}
}

// previewNodes loads all nodes and returns up to max that match expr.
func previewNodes(ctx context.Context, db *gorm.DB, expression string, max int) ([]model.Node, error) {
	// Load all nodes with their latest streaming results and source IDs.
	//
	// 只取过滤器会用到的列；raw 现在用于 RawConfig，与分发口径一致。
	var nodes []model.Node
	if err := db.WithContext(ctx).Select(
		"id, server, protocol, password, hash, region, region_source, alive, score, raw",
	).Where("archived_at IS NULL").Find(&nodes).Error; err != nil {
		return nil, err
	}

	// Preload streaming (latest deep check) for each node.
	//
	// 用 GROUP BY 聚合 + JOIN，而不是
	//   WHERE checked_at = (SELECT MAX(...) ...)
	// 后者是相关子查询，会对每一行重算一次最大值：node_initial_checks
	// 有 65 万行时实测要 5.9 秒。改成按 id 聚合后能走主键索引 + 并行扫描，
	// 同样的数据只要 150ms，快约 39 倍。
	type streamRow struct {
		NodeID          uuid.UUID `gorm:"column:node_id"`
		StreamingResult string    `gorm:"column:streaming_result"`
	}
	streamMap := make(map[string]string)
	if len(nodes) > 0 {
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
			// A silently emptied map is worse than a failure: every node then
			// evaluates with no streaming flags and the preview reports a
			// confident, wrong answer.
			return nil, fmt.Errorf("load streaming results: %w", err)
		}
		for _, r := range rows {
			streamMap[r.NodeID.String()] = r.StreamingResult
		}
	}

	// Preload source IDs.
	// 只取两列，node_sources 没有其它字段，但显式声明列名能避免
	// SELECT * 在将来加列时悄悄变宽。
	sourceMap := make(map[string][]string)
	if len(nodes) > 0 {
		var mappings []model.NodeSource
		if err := db.WithContext(ctx).Select("node_id, source_id").Find(&mappings).Error; err != nil {
			return nil, fmt.Errorf("load node sources: %w", err)
		}
		for _, m := range mappings {
			nid := m.NodeID.String()
			sourceMap[nid] = append(sourceMap[nid], m.SourceID.String())
		}
	}

	// Preload source details so Sources/SourcePriority expressions see the
	// same values distribution sees (A-02); a failed load must not degrade
	// into silently empty source lists.
	var sources map[string]filter.SourceData
	if len(nodes) > 0 {
		var err error
		sources, err = loadFilterSources(ctx, db)
		if err != nil {
			return nil, fmt.Errorf("load filter sources: %w", err)
		}
	}

	// Preload latest initial-check latency per node (for the Latency filter field).
	// 同上，换成 GROUP BY 聚合，这是最大的热点表（65 万行）。「最新」统一为 checked_at DESC, id DESC，与节点列表/详情口径一致（审计 7-6）。
	latencyMap := make(map[string]int)
	if len(nodes) > 0 {
		type latRow struct {
			NodeID    uuid.UUID `gorm:"column:node_id"`
			LatencyMs int       `gorm:"column:latency_ms"`
		}
		var rows []latRow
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
			Scan(&rows).Error; err != nil {
			// An empty latency map makes every node evaluate with Latency = -1
			// (the sentinel below), so "Latency > 500" silently matches nothing
			// and the operator concludes there are no slow nodes.
			return nil, fmt.Errorf("load initial-check latencies: %w", err)
		}
		for _, r := range rows {
			latencyMap[r.NodeID.String()] = r.LatencyMs
		}
	}

	var result []model.Node
	for _, n := range nodes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(result) >= max {
			break
		}
		nid := n.ID.String()
		lat, hasLatency := latencyMap[nid]
		env := handlerNodeEnv(n, sourceMap[nid], sources, lat, hasLatency, streamMap[nid])
		ok, err := filter.EvalBool(expression, env)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errPreviewExpr, err)
		}
		if ok {
			result = append(result, n)
		}
	}
	return result, nil
}

// previewSources loads all sources and returns up to max that match expr.
func previewSources(ctx context.Context, db *gorm.DB, expression string, max int) ([]model.Source, error) {
	var sources []model.Source
	if err := db.WithContext(ctx).Find(&sources).Error; err != nil {
		return nil, err
	}

	var result []model.Source
	for _, s := range sources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(result) >= max {
			break
		}
		env := filter.SourceFilterEnv{
			ID:         s.ID.String(),
			Identifier: s.Identifier,
			Info:       s.Info,
			Status:     s.Status,
			Type:       s.Type,
			Origin:     s.Origin,
		}
		ok, err := filter.EvalBool(expression, env)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errPreviewExpr, err)
		}
		if ok {
			result = append(result, s)
		}
	}
	return result, nil
}

// streamingDecodeFailures counts malformed streaming_result rows so a
// corrupt row is distinguishable from "no result" in the logs (audit 6-8).
var streamingDecodeFailures atomic.Int64

// decodeStreamingMap decodes a JSON streaming result string.
func decodeStreamingMap(raw string) map[string]bool {
	if raw == "" {
		return nil
	}
	var m map[string]bool
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		log.Warn().Err(err).Int64("total", streamingDecodeFailures.Add(1)).
			Msg("filter preview: invalid streaming result JSON")
		return nil
	}
	return m
}
