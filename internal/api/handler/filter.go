package handler

import (
	"context"
	"encoding/json"
	"errors"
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
			var invalid expressionError
			if errors.As(err, &invalid) {
				response.BadRequest(c, "filter expression error: "+err.Error())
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
		c.JSON(http.StatusOK, api.FilterPreviewResponse{Nodes: &summaries, Truncated: &truncated})

	case api.FilterPreviewRequestTargetSource:
		sources, err := previewSources(c.Request.Context(), h.db, req.Expr, maxPreview+1)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			var invalid expressionError
			if errors.As(err, &invalid) {
				response.BadRequest(c, "filter expression error: "+err.Error())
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
		c.JSON(http.StatusOK, api.FilterPreviewResponse{Sources: &summaries, Truncated: &truncated})
	}
}

// Preview stops at the first match beyond the visible limit. Search continues
// through all batches to report the exact total.
func previewNodes(ctx context.Context, db *gorm.DB, expr string, max int) ([]model.Node, error) {
	var result []model.Node
	if max <= 0 {
		return nil, nil
	}
	err := scanNodes(ctx, db, expr, func(n model.Node) bool {
		result = append(result, n)
		return len(result) < max
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func previewSources(ctx context.Context, db *gorm.DB, expr string, max int) ([]model.Source, error) {
	if max <= 0 {
		return nil, nil
	}
	var ids []uuid.UUID
	err := scanSources(ctx, db, expr, func(s model.Source) bool {
		ids = append(ids, s.ID)
		return len(ids) < max
	})
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	// Only matching rows need the content preview and usage fields.
	var result []model.Source
	if err := db.WithContext(ctx).Where("id IN ?", ids).Order("id").Find(&result).Error; err != nil {
		return nil, err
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
