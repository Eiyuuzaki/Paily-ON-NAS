package fetcher

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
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
	// db backs the fetch-result inbox (P0-4 / F02).
	db *gorm.DB
	// inboxWake wakes the inbox worker (buffered 1, non-blocking signal).
	inboxWake chan struct{}
}

// NewHandler creates a new fetcher handler. tasks may be nil; db may be nil in
// tests that do not exercise the inbox.
func NewHandler(svc *source.Service, upsert NodeUpsertPort, rebuild RebuildTrigger, tasks *safe.Group, db *gorm.DB) *Handler {
	return &Handler{sourceSvc: svc, upsertPort: upsert, rebuild: rebuild, tasks: tasks, db: db, inboxWake: make(chan struct{}, 1)}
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
	// The batch is stored durably in the fetch inbox BEFORE the 200: the old
	// path answered 200 and processed in a detached goroutine, so a crash
	// between the two lost the batch for good (round 4 P0-4 / F02).
	// "processed" now means persisted — the inbox worker consumes the rows.
	rows := make([]model.FetchInbox, 0, len(req.Results))
	now := time.Now()
	for _, r := range req.Results {
		payload, err := json.Marshal(r)
		if err != nil {
			response.InternalError(c, "failed to encode fetch result")
			return
		}
		rows = append(rows, model.FetchInbox{ID: uuid.New(), CreatedAt: now, Payload: payload, NextAttemptAt: now})
	}
	if len(rows) > 0 {
		if err := h.db.WithContext(c.Request.Context()).Create(&rows).Error; err != nil {
			response.InternalError(c, "failed to persist fetch results")
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"processed": len(rows)})
	h.signalInbox()
}

// processOne applies one fetch result: record its history, upsert nodes,
// store usage info, then evaluate the fetch-dead verdict. A non-nil error
// leaves the inbox row pending for the worker to retry.
func (h *Handler) processOne(ctx context.Context, r api.FetchResult) error {
	sourceID := r.SourceId

	// F03: an omitted NodeCount is derived from the node list — a successful
	// fetch must never be recorded as zero nodes just because the count was
	// missing.
	nodeCount := nodeCountOf(r)

	// 1. Record fetch history.
	if err := h.sourceSvc.AddFetchHistory(ctx, sourceID, r.Success, nodeCount); err != nil {
		return fmt.Errorf("save fetch history: %w", err)
	}

	// 2. Upsert nodes.
	rawNodes := marshalNodes(r.Nodes)
	if err := h.upsertPort.UpsertFromFetchResult(ctx, sourceID, r.Success, rawNodes); err != nil {
		return fmt.Errorf("node upsert: %w", err)
	}

	// 2b. Store quota info from subscription-userinfo header.
	if r.UsageInfo != nil {
		if err := h.sourceSvc.UpdateUsage(ctx, sourceID, r.UsageInfo.Upload, r.UsageInfo.Download, r.UsageInfo.Total, r.UsageInfo.Expire); err != nil {
			log.Warn().Err(err).Str("source_id", sourceID.String()).Msg("failed to update usage info")
		}
	}

	// 3. Evaluate dead logic. MarkFetchDeadAndClean re-checks the verdict
	// inside its transaction: a success recorded in between must veto the
	// death (9-F05 TOCTOU).
	isDead, err := h.sourceSvc.EvaluateFetchDead(ctx, sourceID)
	if err != nil {
		return fmt.Errorf("dead check: %w", err)
	}
	if isDead {
		if err := h.sourceSvc.MarkFetchDeadAndClean(ctx, sourceID); err != nil {
			return fmt.Errorf("mark dead: %w", err)
		}
		log.Info().Str("source_id", sourceID.String()).
			Time("marked_at", time.Now()).
			Msg("source marked dead by fetch dead logic")
	}
	return nil
}

// nodeCountOf is the authoritative node count of a fetch result: the supplied
// count when present, else the length of the node list.
func nodeCountOf(r api.FetchResult) int {
	if r.NodeCount != nil {
		return *r.NodeCount
	}
	if r.Nodes != nil {
		return len(*r.Nodes)
	}
	return 0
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
