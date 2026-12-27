package checker

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/api/middleware"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/checkqueue"
	nodePkg "github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// Claim before sending. A dropped response can be retried with the same ID.
func (h *Handler) getUrgentNodes(c *gin.Context) {
	id, ok := checkRunIDFromHeader(c)
	if !ok || id == uuid.Nil {
		response.BadRequest(c, "urgent requests require X-Check-Run-Id")
		return
	}
	minutes, err := strconv.Atoi(c.GetHeader("X-Check-Lease-Minutes"))
	if err != nil || minutes < 1 || minutes > 1440 {
		response.BadRequest(c, "invalid lease duration")
		return
	}
	nodes, err := checkqueue.Claim(h.db.WithContext(c.Request.Context()), middleware.CheckerTagFromCtx(c), id, time.Duration(minutes+1)*time.Minute)
	if errors.Is(err, checkqueue.ErrLease) {
		c.Status(http.StatusConflict)
		return
	}
	if err != nil {
		checkDBError(c, "failed to claim urgent checks", err)
		return
	}
	// B1-2: same dispatch-time DNS revalidation as GetNodes. Dropped nodes
	// keep their lease until it expires or this round's Acknowledge
	// releases unmeasured rows, so they are re-claimed later rather than
	// failure-voted during a DNS outage.
	nodes = dispatchableNodes(c.Request.Context(), nodes, nodePkg.ReservedHostClasses)
	h.recordDispatchIdentities(middleware.CheckerTagFromCtx(c), nodes)
	c.Header("Cache-Control", "no-store")
	c.Header("X-Check-Run-Id", id.String())

	entries := make([]gin.H, 0, len(nodes))
	for _, n := range nodes {
		e := gin.H{
			"hash":     n.Hash,
			"id":       n.ID,
			"protocol": n.Protocol,
			"server":   n.Server,
		}
		if n.Raw != "" {
			var rawMap map[string]interface{}
			if err := json.Unmarshal([]byte(n.Raw), &rawMap); err == nil {
				pinRawServer(rawMap, n.Server, n.DispatchHost)
				e["raw"] = rawMap
			}
		}
		entries = append(entries, e)
	}
	c.JSON(http.StatusOK, gin.H{"nodes": entries})
}

// UrgentEnqueue handles POST /api/v1/check/urgent.
//
// The operator's "check this now" switch: named nodes, or every active node of a
// named source, are put in front of the rotation for exactly one round. This is
// what makes adding a source a seconds-long operation instead of restarting the
// checker and re-probing the whole rotation.
//
// Nothing here probes anything. It only records intent; the checker picks it up
// on its next poll (see cmd/checker), which is also why this endpoint stays cheap
// and cannot be used to amplify load.
// maxUrgentNodeIDs bounds one enqueue request: the 8MiB body limit alone
// admits ~200k UUIDs, whose IN expansions exceed PostgreSQL's parameter
// ceiling and 500 (B2-S6).
const maxUrgentNodeIDs = 5000

type urgentRequest struct {
	NodeIDs   []string `json:"node_ids"`
	SourceIDs []string `json:"source_ids"`
}

func (h *Handler) UrgentEnqueue(c *gin.Context) {
	var req urgentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	// Bound parsing work up front: the 8MiB body alone admits ~200k
	// UUID strings, and source expansion would query per batch.
	if len(req.NodeIDs) > maxUrgentNodeIDs || len(req.SourceIDs) > maxUrgentNodeIDs {
		c.JSON(http.StatusBadRequest, gin.H{"error": "too many node ids (max 5000)"})
		return
	}

	ids := make([]uuid.UUID, 0, len(req.NodeIDs)+8)
	seenIDs := make(map[uuid.UUID]struct{}, len(req.NodeIDs))
	addID := func(id uuid.UUID) bool {
		if _, ok := seenIDs[id]; !ok {
			seenIDs[id] = struct{}{}
			ids = append(ids, id)
			return true
		}
		return false
	}
	var invalid int
	for _, raw := range req.NodeIDs {
		id, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			invalid++
			continue
		}
		addID(id)
	}

	// Source expansion is resolved here, not in the checker: the checker works in
	// node ids and has no source vocabulary.
	var expanded int
	if len(req.SourceIDs) > 0 {
		sourceIDs := make([]uuid.UUID, 0, len(req.SourceIDs))
		for _, raw := range req.SourceIDs {
			id, err := uuid.Parse(strings.TrimSpace(raw))
			if err != nil {
				invalid++
				continue
			}
			sourceIDs = append(sourceIDs, id)
		}
		for _, batch := range chunkUUIDs(sourceIDs, maxUrgentNodeIDs) {
			var nodeIDs []uuid.UUID
			if err := h.db.WithContext(c.Request.Context()).Raw(
				// R15/A-7: bound the expansion in SQL; loading a huge source
				// in full before the cap check defeats the request bound.
				"SELECT DISTINCT ns.node_id FROM node_sources ns JOIN nodes n ON n.id = ns.node_id"+
					" WHERE ns.source_id IN ? AND n.archived_at IS NULL LIMIT ?", batch, maxUrgentNodeIDs+1).
				Scan(&nodeIDs).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "source lookup failed"})
				log.Error().Err(err).Msg("check: urgent enqueue source lookup failed")
				return
			}
			for _, nodeID := range nodeIDs {
				if addID(nodeID) {
					expanded++
				}
			}
			if len(ids) > maxUrgentNodeIDs {
				break
			}
		}
	}

	if len(ids) > maxUrgentNodeIDs {
		c.JSON(http.StatusBadRequest, gin.H{"error": "too many node ids (max 5000)"})
		return
	}

	db := h.db.WithContext(c.Request.Context())
	if len(ids) == 0 {
		pending, err := checkqueue.Count(db)
		if err != nil {
			checkDBError(c, "failed to read urgent queue", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"queued": 0, "pending": pending, "invalid": invalid})
		return
	}

	// Tell the operator up front what will be skipped, instead of queueing work
	// that the round is going to discard: a node whose CF account has spent its
	// quota is not probed at all (see getUrgentNodes).
	var exhaustedIDs []uuid.UUID
	dialect := h.db.Dialector.Name()
	for _, batch := range chunkUUIDs(ids, maxUrgentNodeIDs) {
		query := `
		SELECT n.id FROM nodes n
		WHERE n.id IN ?
		  AND n.cf_account_id IS NOT NULL
		  AND EXISTS (
		      SELECT 1 FROM configs q
		      WHERE q.key = 'cf_exhausted_ids'
		        AND ` + idListContainsExpr("q.value", "n.cf_account_id", dialect) + `
		        AND EXISTS (SELECT 1 FROM configs d WHERE d.key = 'cf_exhausted_day'
		          AND d.value = ?)
		  )`
		if err := h.db.WithContext(c.Request.Context()).Raw(
			query, batch, time.Now().UTC().Format("2006-01-02"),
		).Scan(&exhaustedIDs).Error; err != nil {
			checkDBError(c, "failed to read exhausted accounts", err)
			return
		}
	}
	// R15/A-8: exhausted nodes are removed before enqueueing, not merely
	// counted — queued, they would occupy MaxQueue slots and be deferred by
	// Claim until the quota reset while the response called them skipped.
	exhaustedSet := make(map[uuid.UUID]struct{}, len(exhaustedIDs))
	for _, id := range exhaustedIDs {
		exhaustedSet[id] = struct{}{}
	}
	filtered := ids[:0]
	for _, id := range ids {
		if _, ok := exhaustedSet[id]; ok {
			continue
		}
		filtered = append(filtered, id)
	}
	exhausted := len(ids) - len(filtered)
	ids = filtered
	if len(ids) == 0 {
		pending, err := checkqueue.Count(db)
		if err != nil {
			checkDBError(c, "failed to read urgent queue", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"queued": 0, "pending": pending, "from_sources": expanded,
			"skipped_exhausted": exhausted, "invalid": invalid,
			"capped_at_max_queue": pending >= checkqueue.MaxQueue,
		})
		return
	}

	added, total, err := checkqueue.Enqueue(db, ids)
	if err != nil {
		checkDBError(c, "failed to update urgent queue", err)
		return
	}
	// The queue is bounded: say so instead of silently dropping the tail.
	c.JSON(http.StatusOK, gin.H{
		"queued":              added,
		"pending":             total,
		"from_sources":        expanded,
		"skipped_exhausted":   exhausted,
		"invalid":             invalid,
		"capped_at_max_queue": total >= checkqueue.MaxQueue,
	})
}

// UrgentPending handles GET /api/v1/check/pending.
//
// The checker polls this instead of waiting for its cron tick, so an enqueue is
// acted on within a poll interval. It is deliberately a count: the checker has no
// business reading the ids, and a count cannot leak node identity to a caller
// holding only a checker secret.
func (h *Handler) UrgentPending(c *gin.Context) {
	pending, err := checkqueue.Count(h.db.WithContext(c.Request.Context()))
	if err != nil {
		checkDBError(c, "failed to read urgent queue", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"pending": pending})
}
