package fetcher

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/gin-gonic/gin"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/rs/zerolog/log"
)

// RebuildTrigger asks the distribution snapshot to reload. Nodes upserted by
// the ingest path stay invisible to every subscription until it runs, so the
// ingest path requests it instead of waiting for the next checker cycle.
type RebuildTrigger interface {
	TriggerRebuild(context.Context)
}

// Handler handles fetcher-facing HTTP endpoints (service-auth protected).
type Handler struct {
	sourceSvc  *source.Service
	upsertPort NodeUpsertPort
	rebuild    RebuildTrigger
	// tasks tracks detached ingestion so shutdown can wait for it and a panic
	// in it cannot take the process down.
	tasks *safe.Group
}

// NewHandler creates a new fetcher handler. tasks may be nil.
func NewHandler(svc *source.Service, upsert NodeUpsertPort, rebuild RebuildTrigger, tasks *safe.Group) *Handler {
	return &Handler{sourceSvc: svc, upsertPort: upsert, rebuild: rebuild, tasks: tasks}
}

// runDetached starts fn off the request goroutine with panic protection and,
// when a task group is configured, shutdown tracking.
func (h *Handler) runDetached(name string, fn func()) {
	if h.tasks != nil {
		h.tasks.Go(name, fn)
		return
	}
	safe.Go(name, fn)
}

// GetSources handles GET /api/v1/fetch/sources.
// Returns all active sources for the fetcher to poll.
func (h *Handler) GetSources(c *gin.Context) {
	srcs, err := h.sourceSvc.ActiveSources(c.Request.Context())
	if err != nil {
		response.InternalError(c, "failed to load sources")
		return
	}

	details := make([]api.SourceDetail, 0, len(srcs))
	for i := range srcs {
		s := &srcs[i]
		st := api.SourceDetailStatus(s.Status)
		tp := api.SourceDetailType(s.Type)
		details = append(details, api.SourceDetail{
			Id:         openapi_types.UUID(s.ID),
			Identifier: s.Identifier,
			Info:       s.Info,
			Content:    &s.Content,
			Status:     st,
			Type:       tp,
			IgnoreDead: &s.IgnoreDead,
			CreatedAt:  &s.CreatedAt,
			UpdatedAt:  &s.UpdatedAt,
		})
	}
	c.JSON(http.StatusOK, api.FetchSourcesResponse{Sources: details})
}

func int64Value(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// PostResults handles POST /api/v1/fetch/results.
// For each result:
//  1. Record fetch history.
//  2. Upsert nodes.
//  3. Evaluate fetch dead logic; mark dead and clean up if triggered.
func (h *Handler) PostResults(c *gin.Context) {
	var req api.FetchResultsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}

	// An explicitly empty snapshot clears mappings. Missing data is not a
	// snapshot: don't let a malformed success remove an entire source.
	for _, result := range req.Results {
		if !validSnapshot(result) {
			response.BadRequest(c, "invalid fetch result")
			return
		}
	}
	processed := len(req.Results)
	c.JSON(http.StatusOK, gin.H{"processed": processed})

	results := req.Results
	h.runDetached("fetcher-post-results", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()

		start := time.Now()
		log.Info().Int("count", len(results)).Msg("fetcher: processing results started")

		for _, r := range results {
			sourceID := r.SourceId

			nodeCount := 0
			if r.NodeCount != nil {
				nodeCount = *r.NodeCount
			}

			// 1. Record fetch history.
			historyErr := h.sourceSvc.AddFetchHistory(ctx, sourceID, r.Success, nodeCount)
			if historyErr != nil {
				log.Error().Err(historyErr).Str("source_id", sourceID.String()).Msg("failed to save fetch history")
			}

			// 2. Upsert nodes.
			rawNodes := marshalNodes(r.Nodes)
			if err := h.upsertPort.UpsertFromFetchResult(ctx, sourceID, r.Success, rawNodes); err != nil {
				log.Error().Err(err).Str("source_id", sourceID.String()).Msg("node upsert failed")
			}

			// 2b. Store quota info from subscription-userinfo header.
			if r.UsageInfo != nil {
				if err := h.sourceSvc.UpdateUsage(ctx, sourceID, r.UsageInfo.Upload, r.UsageInfo.Download, r.UsageInfo.Total, r.UsageInfo.Expire); err != nil {
					log.Warn().Err(err).Str("source_id", sourceID.String()).Msg("failed to update usage info")
				}
			}

			// A missing success in the history can turn a healthy source into a
			// dead one. Only evaluate against a successfully recorded round.
			if historyErr != nil {
				continue
			}
			// 3. Evaluate dead logic.
			isDead, err := h.sourceSvc.EvaluateFetchDead(ctx, sourceID)
			if err != nil {
				log.Error().Err(err).Str("source_id", sourceID.String()).Msg("dead check failed")
			} else if isDead {
				if err := h.sourceSvc.MarkDeadAndClean(ctx, sourceID); err != nil {
					log.Error().Err(err).Str("source_id", sourceID.String()).Msg("mark dead failed")
				} else {
					log.Info().Str("source_id", sourceID.String()).
						Time("marked_at", time.Now()).
						Msg("source marked dead by fetch dead logic")
				}
			}
		}
		// Every upsert above changed what should be distributed. Rebuild once
		// for the whole batch (the trigger debounces internally) so new nodes
		// reach subscriptions now, not at the next 2-hour checker cycle.
		if h.rebuild != nil {
			h.rebuild.TriggerRebuild(ctx)
		}
		log.Info().Int("count", len(results)).Dur("elapsed", time.Since(start)).Msg("fetcher: processing results finished")
	})
}

func validSnapshot(r api.FetchResult) bool {
	if r.SourceId == (openapi_types.UUID{}) {
		return false
	}
	if !r.Success {
		return true
	}
	if r.Nodes == nil {
		return r.NodeCount != nil && *r.NodeCount == 0
	}
	if r.NodeCount != nil && *r.NodeCount != len(*r.Nodes) {
		return false
	}
	for _, entry := range *r.Nodes {
		if len(entry) == 0 {
			return false
		}
	}
	return true
}

// marshalNodes converts the generic map nodes from the API request into
// []json.RawMessage for downstream processing.
func marshalNodes(nodes *[]map[string]interface{}) []json.RawMessage {
	if nodes == nil {
		return nil
	}
	out := make([]json.RawMessage, 0, len(*nodes))
	for _, n := range *nodes {
		b, err := json.Marshal(n)
		if err != nil {
			continue
		}
		out = append(out, b)
	}
	return out
}

// Compile-time check that openapi_types is used (avoids unused import).
var _ = openapi_types.UUID{}
