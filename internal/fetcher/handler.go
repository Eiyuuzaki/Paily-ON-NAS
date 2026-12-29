package fetcher

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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
	// processOneFn is an optional test seam for processOne side effects.
	processOneFn func(context.Context, uuid.UUID, api.FetchResult) error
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

// runDetachedLoop is runDetached for resident workers: a panic restarts the
// loop with backoff instead of leaving it silently dead (reaudit5 M2).
func (h *Handler) runDetachedLoop(ctx context.Context, name string, fn func()) {
	if h.tasks != nil {
		h.tasks.GoLoop(ctx, name, fn)
		return
	}
	safe.GoLoop(ctx, name, fn)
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
			// The fetcher echoes this back in FetchResult.content_hash
			// so usage is versioned by what was fetched, not by what
			// is current when the result is admitted.
			ContentHash: &s.ContentHash,
			Status:      st,
			Type:        tp,
			IgnoreDead:  &s.IgnoreDead,
			CreatedAt:   &s.CreatedAt,
			UpdatedAt:   &s.UpdatedAt,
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
//
// Results are persisted in the inbox before responding; ingestion is
// asynchronous. "processed" counts newly accepted inbox rows, not completed
// ingestions, and excludes duplicate pending or recently processed
// payloads. A pending or recently processed payload that an intervening
// same-source result has superseded is re-admitted as a recovery (F03):
// X, Y, X drains to X, not Y. When capacity is exhausted, admitted rows
// are committed and 503 reports "processed" and "deferred" counts. Retry
// the whole batch; admitted rows that are still pending or were recently
// processed are discarded as duplicates, while deferred recovery rows are
// admitted when the whole batch is retried.
// maxFetchResults bounds one submission: the body limit alone admits
// far more rows than a fetch round can legitimately produce, and each
// becomes an inbox row (verify 9-S05).
const (
	maxFetchResults = 20000
	// maxNodesPerResult bounds one fetch result; the body limit alone still
	// admits a huge number of tiny node objects (C-07).
	maxNodesPerResult = 20000
	// maxNodeBytes bounds one node after JSON encoding.
	maxNodeBytes = 64 * 1024
)

func (h *Handler) PostResults(c *gin.Context) {
	var req api.FetchResultsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}
	if len(req.Results) > maxFetchResults {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "too many results"})
		return
	}

	for _, result := range req.Results {
		if !validSnapshot(result) {
			response.BadRequest(c, "invalid fetch result")
			return
		}
	}

	rows := make([]model.FetchInbox, 0, len(req.Results))
	now := time.Now()
	for _, r := range req.Results {
		payload, err := json.Marshal(r)
		if err != nil {
			response.InternalError(c, "failed to encode fetch result")
			return
		}
		dedupeKey := inboxDedupeKey(payload)
		sourceID := uuid.UUID(r.SourceId)
		row := model.FetchInbox{
			ID:            uuid.New(),
			CreatedAt:     now,
			SourceID:      &sourceID,
			Payload:       payload,
			DedupeKey:     &dedupeKey,
			NextAttemptAt: now,
		}
		if r.ContentHash != nil {
			row.ContentHash = *r.ContentHash
		}
		rows = append(rows, row)
	}

	inserted := 0
	deferred := 0
	if len(rows) > 0 {
		inboxAdmissionMu.Lock()
		defer inboxAdmissionMu.Unlock()
		err := h.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
			// Serialize admission across processes as well as local
			// handlers, so counting and inserting cannot exceed the cap.
			if tx.Dialector.Name() == "postgres" {
				if err := tx.Exec("LOCK TABLE fetch_inbox IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
					return err
				}
			}
			now = time.Now()
			for i := range rows {
				rows[i].CreatedAt = now
				rows[i].NextAttemptAt = now
			}
			var pending struct {
				Count        int64
				LastPosition int64
			}
			if err := tx.Model(&model.FetchInbox{}).
				Where("processed_at IS NULL").
				Select("count(*) AS count, coalesce(max(queue_position), 0) AS last_position").
				Take(&pending).Error; err != nil {
				return err
			}
			pendingCount := pending.Count
			nextPosition := pending.LastPosition + 1

			batchKeys := make(map[string]struct{}, len(rows))
			batchKeyList := make([]string, 0, len(rows))
			batchSourceIDs := make([]uuid.UUID, 0, len(rows))
			batchSources := make(map[uuid.UUID]struct{}, len(rows))
			for i := range rows {
				if _, ok := batchKeys[*rows[i].DedupeKey]; !ok {
					batchKeys[*rows[i].DedupeKey] = struct{}{}
					batchKeyList = append(batchKeyList, *rows[i].DedupeKey)
				}
				if _, ok := batchSources[*rows[i].SourceID]; !ok {
					batchSources[*rows[i].SourceID] = struct{}{}
					batchSourceIDs = append(batchSourceIDs, *rows[i].SourceID)
				}
			}

			type interveningKey struct{ id uuid.UUID }
			type interveningEntry struct {
				hasIntervening bool
				batchInserts   int
			}
			interveningCache := make(map[interveningKey]interveningEntry)
			batchInserts := make(map[uuid.UUID]int)
			var bulkMaxPos map[uuid.UUID]int64

			// Positive intervening verdicts are monotonic (admission never
			// deletes rows); cached negatives must be re-checked once this
			// batch inserts more rows for the same source.
			hasInterveningFor := func(existing model.FetchInbox, row *model.FetchInbox) (bool, error) {
				sourceID := *row.SourceID
				if batchInserts[sourceID] > 0 {
					return true, nil
				}
				ik := interveningKey{id: existing.ID}
				entry, cached := interveningCache[ik]
				if cached && (entry.hasIntervening || entry.batchInserts == batchInserts[sourceID]) {
					return entry.hasIntervening, nil
				}
				var has bool
				if existing.ProcessedAt == nil {
					if bulkMaxPos == nil {
						bulkMaxPos = make(map[uuid.UUID]int64)
						// Only keyed rows represent intervening changes; legacy,
						// retired, and terminal null-key rows do not.
						// Excluding batch keys preserves whole-batch retry dedupe.
						// Chunk sources so source+key parameters stay
						// under driver limits on a maximum-size batch.
						for start := 0; start < len(batchSourceIDs); start += 500 {
							end := min(start+500, len(batchSourceIDs))
							var bulkRows []struct {
								SourceID uuid.UUID
								MaxPos   int64
							}
							if err := tx.Model(&model.FetchInbox{}).
								Select("source_id, max(queue_position) AS max_pos").
								Where("source_id IN ? AND dedupe_key IS NOT NULL AND dedupe_key NOT IN ?", batchSourceIDs[start:end], batchKeyList).
								Group("source_id").Scan(&bulkRows).Error; err != nil {
								return false, err
							}
							for _, bulkRow := range bulkRows {
								bulkMaxPos[bulkRow.SourceID] = bulkRow.MaxPos
							}
						}
					}
					has = bulkMaxPos[sourceID] > existing.QueuePosition
				} else {
					var intervening int64
					// Processed rows order by created_at: queue_position is
					// assigned from the pending maximum, so a later row can
					// reuse a processed row's position. Equal created_at
					// marks same-batch siblings, whose retry is a duplicate.
					if err := tx.Model(&model.FetchInbox{}).
						Where("source_id = ? AND id <> ? AND "+dbtime.Column(tx, "created_at")+" > ? AND dedupe_key IS NOT NULL AND dedupe_key NOT IN ?",
							sourceID, existing.ID, dbtime.Value(tx, existing.CreatedAt), batchKeyList).
						Count(&intervening).Error; err != nil {
						return false, err
					}
					has = intervening > 0
				}
				interveningCache[ik] = interveningEntry{hasIntervening: has, batchInserts: batchInserts[sourceID]}
				return has, nil
			}

			isDuplicateRow := func(existing model.FetchInbox, found bool, row *model.FetchInbox) (bool, error) {
				if !found {
					return false, nil
				}
				if existing.ProcessedAt == nil {
					hasIntervening, err := hasInterveningFor(existing, row)
					if err != nil {
						return false, err
					}
					return !hasIntervening, nil
				} else if existing.ProcessedAt.After(now.Add(-inboxTombstoneWindow)) {
					hasIntervening, err := hasInterveningFor(existing, row)
					if err != nil {
						return false, err
					}
					return !hasIntervening, nil
				}
				return false, nil
			}

			// Capacity-boundary fast path: probe dedupe keys in chunks and stop
			// at the first row that would actually be inserted. Pure duplicates
			// (pending or live tombstones) still return 200 processed:0; only a
			// batch containing genuinely new work reports 503 deferred. Neither
			// path inserts or retires tombstones, so deferred keys stay untouched.
			if pendingCount >= inboxPendingLimit {
				type representedOrder struct {
					createdAt time.Time
					position  int64
				}
				lessOrder := func(a, b representedOrder) bool {
					return a.createdAt.Before(b.createdAt) ||
						(a.createdAt.Equal(b.createdAt) && a.position < b.position)
				}
				represented := make(map[string]representedOrder, len(rows))
				sourceMax := make(map[uuid.UUID]representedOrder)
				for start := 0; start < len(rows); start += 1000 {
					end := min(start+1000, len(rows))
					chunkKeys := make([]string, 0, end-start)
					for j := start; j < end; j++ {
						chunkKeys = append(chunkKeys, *rows[j].DedupeKey)
					}
					var chunkFound []model.FetchInbox
					if err := tx.Select("id", "source_id", "dedupe_key", "processed_at", "created_at", "queue_position").
						Where("dedupe_key IN ?", chunkKeys).Find(&chunkFound).Error; err != nil {
						return err
					}
					byKey := make(map[string]model.FetchInbox, len(chunkFound))
					for _, ex := range chunkFound {
						if ex.DedupeKey != nil {
							byKey[*ex.DedupeKey] = ex
						}
					}
					for j := start; j < end; j++ {
						ex, ok := byKey[*rows[j].DedupeKey]
						key := *rows[j].DedupeKey
						if prior, seen := represented[key]; seen {
							if _, exists := sourceMax[*rows[j].SourceID]; exists &&
								lessOrder(prior, sourceMax[*rows[j].SourceID]) {
								// A prior occurrence was superseded in this batch;
								// capacity cannot admit its recovery, so keep retrying.
								deferred = len(rows)
								return nil
							}
						}
						dup, err := isDuplicateRow(ex, ok, &rows[j])
						if err != nil {
							return err
						}
						if !dup {
							deferred = len(rows)
							return nil
						}
						if ok {
							order := representedOrder{createdAt: ex.CreatedAt, position: ex.QueuePosition}
							represented[key] = order
							if max, exists := sourceMax[*rows[j].SourceID]; !exists || lessOrder(max, order) {
								sourceMax[*rows[j].SourceID] = order
							}
						}
					}
				}
				return nil
			}

			// Batch-load source content hashes once per request (chunked for
			// IN-parameter limits) instead of one SELECT per row.
			sourceHash := make(map[uuid.UUID]string)
			needSource := make(map[uuid.UUID]struct{})
			for i := range rows {
				if rows[i].SourceID != nil && rows[i].ContentHash == "" {
					needSource[*rows[i].SourceID] = struct{}{}
				}
			}
			sourceIDs := make([]uuid.UUID, 0, len(needSource))
			for id := range needSource {
				sourceIDs = append(sourceIDs, id)
			}
			for start := 0; start < len(sourceIDs); start += 1000 {
				end := min(start+1000, len(sourceIDs))
				var versions []model.Source
				if err := tx.Select("id", "content_hash").
					Where("id IN ?", sourceIDs[start:end]).Find(&versions).Error; err != nil {
					return err
				}
				for _, v := range versions {
					sourceHash[v.ID] = v.ContentHash
				}
			}
			for i := range rows {
				if rows[i].SourceID != nil && rows[i].ContentHash == "" {
					rows[i].ContentHash = sourceHash[*rows[i].SourceID]
				}
			}

			// Batch-load existing dedupe keys (pending rows and tombstones).
			keys := make([]string, 0, len(rows))
			seenKey := make(map[string]struct{}, len(rows))
			for i := range rows {
				key := *rows[i].DedupeKey
				if _, ok := seenKey[key]; !ok {
					seenKey[key] = struct{}{}
					keys = append(keys, key)
				}
			}
			existingByKey := make(map[string]model.FetchInbox, len(keys))
			for start := 0; start < len(keys); start += 1000 {
				end := min(start+1000, len(keys))
				var found []model.FetchInbox
				if err := tx.Select("id", "source_id", "dedupe_key", "processed_at", "created_at", "queue_position").
					Where("dedupe_key IN ?", keys[start:end]).Find(&found).Error; err != nil {
					return err
				}
				for _, ex := range found {
					if ex.DedupeKey != nil {
						existingByKey[*ex.DedupeKey] = ex
					}
				}
			}

			// Track which ordered row represents each key as the batch is
			// visited. A repeat is a recovery only when a later same-source
			// row has superseded that representative.
			// batchInsertedRowID remembers the row this batch inserted for a
			// key so a recovery repeat can retire its dedupe key first.
			type representedOrder struct {
				createdAt time.Time
				position  int64
			}
			lessOrder := func(a, b representedOrder) bool {
				return a.createdAt.Before(b.createdAt) ||
					(a.createdAt.Equal(b.createdAt) && a.position < b.position)
			}
			batchAdmitted := make(map[string]bool, len(rows))
			represented := make(map[string]representedOrder, len(rows))
			sourceMax := make(map[uuid.UUID]representedOrder)
			batchInsertedRowID := make(map[string]uuid.UUID, len(rows))

			for i := range rows {
				row := &rows[i]
				key := *row.DedupeKey
				recovery := false
				if prior, seen := represented[key]; seen {
					if !batchAdmitted[key] {
						// Previous occurrence was deferred for capacity;
						// capacity only fills further within this batch.
						deferred++
						continue
					}
					if max, exists := sourceMax[*row.SourceID]; !exists || !lessOrder(prior, max) {
						continue
					}
					// Recovery repeat: fall through as a new occurrence.
					recovery = true
				}

				existing, found := existingByKey[key]
				if found && !recovery {
					if existing.ProcessedAt == nil {
						hasIntervening, err := hasInterveningFor(existing, row)
						if err != nil {
							return err
						}
						if !hasIntervening {
							log.Info().Str("fetch_inbox_id", existing.ID.String()).
								Msg("fetcher: duplicate pending payload discarded")
							batchAdmitted[key] = true
							order := representedOrder{createdAt: existing.CreatedAt, position: existing.QueuePosition}
							represented[key] = order
							if max, ok := sourceMax[*row.SourceID]; !ok || lessOrder(max, order) {
								sourceMax[*row.SourceID] = order
							}
							continue
						}
						// Intervening same-source result superseded the
						// pending row: fall through and re-admit as a
						// recovery, retaining the old pending row (F03).
					} else if existing.ProcessedAt.After(now.Add(-inboxTombstoneWindow)) {
						hasIntervening, err := hasInterveningFor(existing, row)
						if err != nil {
							return err
						}
						if !hasIntervening {
							log.Info().Str("fetch_inbox_id", existing.ID.String()).
								Msg("fetcher: duplicate recently processed payload discarded")
							batchAdmitted[key] = true
							order := representedOrder{createdAt: existing.CreatedAt, position: existing.QueuePosition}
							represented[key] = order
							if max, ok := sourceMax[*row.SourceID]; !ok || lessOrder(max, order) {
								sourceMax[*row.SourceID] = order
							}
							continue
						}
					}
				}
				// Capacity before tombstone retirement (R11): a deferred
				// row must keep its dedupe key tombstone.
				if pendingCount >= inboxPendingLimit {
					deferred++
					batchAdmitted[key] = false
					continue
				}
				batchAdmitted[key] = true
				if found {
					if err := tx.Model(&model.FetchInbox{}).
						Where("id = ?", existing.ID).
						Update("dedupe_key", nil).Error; err != nil {
						return err
					}
				}
				if prevID, ok := batchInsertedRowID[key]; ok && (!found || prevID != existing.ID) {
					if err := tx.Model(&model.FetchInbox{}).
						Where("id = ?", prevID).
						Update("dedupe_key", nil).Error; err != nil {
						return err
					}
				}

				row.QueuePosition = nextPosition
				nextPosition++
				result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(row)
				if result.Error != nil {
					return result.Error
				}
				inserted += int(result.RowsAffected)
				pendingCount += result.RowsAffected
				if result.RowsAffected > 0 && row.SourceID != nil {
					batchInserts[*row.SourceID]++
					batchInsertedRowID[key] = row.ID
					order := representedOrder{createdAt: row.CreatedAt, position: row.QueuePosition}
					represented[key] = order
					if max, ok := sourceMax[*row.SourceID]; !ok || lessOrder(max, order) {
						sourceMax[*row.SourceID] = order
					}
				}
				if result.RowsAffected == 0 {
					log.Info().Str("dedupe_key", key).
						Msg("fetcher: duplicate pending payload discarded")
					if found {
						order := representedOrder{createdAt: existing.CreatedAt, position: existing.QueuePosition}
						represented[key] = order
						if max, ok := sourceMax[*row.SourceID]; !ok || lessOrder(max, order) {
							sourceMax[*row.SourceID] = order
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			response.InternalError(c, "failed to persist fetch results")
			return
		}
	}
	if inserted > 0 {
		h.signalInbox()
	}
	if deferred > 0 {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error":     "fetch inbox is full; retry later",
			"processed": inserted,
			"deferred":  deferred,
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{"processed": inserted})
}

func inboxDedupeKey(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// processOne applies one fetch result: record its history, upsert nodes,
// store usage info, then evaluate the fetch-dead verdict. A non-nil error
// leaves the inbox row pending for the worker to retry.
func (h *Handler) processOne(ctx context.Context, inboxID uuid.UUID, owner string, r api.FetchResult) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sourceID := r.SourceId
	nodeCount := nodeCountOf(r)

	// The inbox row carries the content version captured at admission.
	// Every write below is fenced by it, so a late result from a
	// superseded subscription is skipped instead of deleting the
	// current subscription's mappings and history (F01). Legacy rows
	// carry "" and are treated as the current version.
	contentHash := ""
	if h.db != nil {
		var inbox model.FetchInbox
		if err := h.db.WithContext(ctx).Select("content_hash").Where("id = ?", inboxID).Take(&inbox).Error; err != nil {
			return fmt.Errorf("load fetch inbox content hash: %w", err)
		}
		contentHash = inbox.ContentHash
	}

	// 1. Record fetch history. InboxID makes this write safe to replay.
	if err := h.sourceSvc.AddFetchHistoryVersioned(ctx, sourceID, r.Success, nodeCount, contentHash, inboxID); err != nil {
		if errors.Is(err, model.ErrStaleContentVersion) {
			log.Info().Str("source_id", sourceID.String()).
				Msg("fetch result skipped: content version superseded")
			return nil
		}
		if errors.Is(err, source.ErrSourceDeleted) {
			log.Info().Str("source_id", sourceID.String()).
				Msg("fetch result discarded: source was deleted")
			return nil
		}
		return fmt.Errorf("save fetch history: %w", err)
	}

	// 2. Upsert nodes. Re-verify the lease synchronously before node writes so
	// a lost claim cannot overwrite the current owner's data even between ticks.
	if owner != "" {
		renewed, err := h.renewInboxClaim(ctx, inboxID, owner)
		if err != nil {
			return fmt.Errorf("renew inbox lease before node upsert: %w", err)
		}
		if !renewed {
			return errInboxLeaseLost
		}
	}
	// Failed results must not marshal a potentially unbounded node list;
	// the upsert path ignores nodes on failure (R14 C-04).
	var rawNodes []json.RawMessage
	if r.Success {
		rawNodes = marshalNodes(r.Nodes)
	}
	if err := h.upsertPort.UpsertFromFetchResultVersioned(ctx, sourceID, inboxID, r.Success, rawNodes, contentHash); err != nil {
		if errors.Is(err, model.ErrStaleContentVersion) {
			log.Info().Str("source_id", sourceID.String()).
				Msg("fetch result skipped: content version superseded before node upsert")
			return nil
		}
		if errors.Is(err, source.ErrSourceDeleted) || errors.Is(err, gorm.ErrRecordNotFound) {
			log.Info().Str("source_id", sourceID.String()).
				Msg("fetch result discarded: source was deleted before node upsert")
			return nil
		}
		return fmt.Errorf("node upsert: %w", err)
	}

	// 2b. Store quota info from subscription-userinfo header.
	if r.UsageInfo != nil {
		// A5/F01: usage is versioned by the admission content hash.
		if err := h.sourceSvc.UpdateUsage(ctx, sourceID, contentHash, r.UsageInfo.Upload, r.UsageInfo.Download, r.UsageInfo.Total, r.UsageInfo.Expire); err != nil {
			if !errors.Is(err, source.ErrInvalidUsage) && !errors.Is(err, source.ErrSourceDeleted) {
				return fmt.Errorf("update usage: %w", err)
			}
			log.Warn().Err(err).Str("source_id", sourceID.String()).Msg("failed to update usage info")
		}
	}

	// 3. Evaluate dead logic. MarkFetchDeadAndClean re-checks the verdict
	// under the same source lock as history writes: a new success must veto
	// the death (9-F05 TOCTOU).
	isDead, err := h.sourceSvc.EvaluateFetchDead(ctx, sourceID)
	if err != nil {
		return fmt.Errorf("dead check: %w", err)
	}
	if isDead {
		changed, err := h.sourceSvc.MarkFetchDeadAndCleanVersioned(ctx, sourceID, contentHash)
		if err != nil {
			return fmt.Errorf("mark dead: %w", err)
		}
		if changed {
			log.Info().Str("source_id", sourceID.String()).
				Time("marked_at", time.Now()).
				Msg("source marked dead by fetch dead logic")
		} else {
			log.Debug().Str("source_id", sourceID.String()).
				Msg("source death skipped: protected, already handled, or verdict changed")
		}
	}
	return nil
}

// nodeCountOf derives a successful snapshot's count from its node list; an
// explicit NodeCount is only a consistency check (validSnapshot). Failed
// results keep the supplied count (audit 9-3).
func nodeCountOf(r api.FetchResult) int {
	if r.Success && r.Nodes != nil {
		return len(*r.Nodes)
	}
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
	if r.ContentHash != nil && len(*r.ContentHash) > 128 {
		return false
	}
	if !r.Success {
		// Failed result counts share the node-list cap so fetch history cannot
		// be polluted by unbounded NodeCount values (audit R15/C-07).
		if r.NodeCount != nil && (*r.NodeCount < 0 || *r.NodeCount > maxNodesPerResult) {
			return false
		}
		if r.Nodes != nil && !validNodeList(r.Nodes) {
			return false
		}
		return true
	}
	if r.Nodes == nil {
		return r.NodeCount != nil && *r.NodeCount == 0
	}
	if r.NodeCount != nil && *r.NodeCount != len(*r.Nodes) {
		return false
	}
	return validNodeList(r.Nodes)
}

// validNodeList enforces the shared node-list limits for both success and
// failure snapshots. Failed results can still carry nodes into the inbox
// payload, so they must not bypass count, size, or empty-entry checks
// (R14 C-04).
func validNodeList(nodes *[]map[string]interface{}) bool {
	if len(*nodes) > maxNodesPerResult {
		log.Warn().Int("nodes", len(*nodes)).Msg("fetch result exceeds node count limit")
		return false
	}
	for _, entry := range *nodes {
		if len(entry) == 0 {
			return false
		}
		encoded, err := json.Marshal(entry)
		if err != nil || len(encoded) > maxNodeBytes {
			log.Warn().Err(err).Int("bytes", len(encoded)).Msg("fetch result node exceeds size limit")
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
