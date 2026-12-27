package checker

import (
	"encoding/json"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// normalizeRegionSource prevents unknown wire values from becoming trusted provenance.
func normalizeRegionSource(source *string) string {
	if source == nil {
		return "checker_unspecified"
	}
	switch *source {
	case "native_egress", "legacy_egress", "inbound_mmdb":
		return *source
	default:
		return "checker_unspecified"
	}
}

// buildCheckRecords converts API results into DB model slices.
// Returns: initial checks, deep checks, all node IDs, and region updates.
func stringValue(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func (h *Handler) buildCheckRecords(
	results []api.CheckResult,
	tag string,
	checkRunID uuid.UUID,
	now time.Time,
) (
	initialChecks []model.NodeInitialCheck,
	deepChecks []model.NodeDeepCheck,
	nodeIDs []uuid.UUID,
	regionUpdates map[uuid.UUID]string,
	regionSources map[uuid.UUID]string,
) {
	regionUpdates = make(map[uuid.UUID]string)
	regionSources = make(map[uuid.UUID]string)
	seen := make(map[uuid.UUID]struct{}, len(results))
	// One row per node per submission: a duplicated result replaces the
	// earlier one instead of inserting duplicate history rows.
	initialIndex := make(map[uuid.UUID]int, len(results))
	deepIndex := make(map[uuid.UUID]int, len(results))

	for _, result := range results {
		nodeID := uuid.UUID(result.NodeId)
		if nodeID == uuid.Nil {
			continue
		}
		checkedAt := checkTimestamp(result.CheckedAt, now)

		initial := model.NodeInitialCheck{
			NodeID:     nodeID,
			CheckRunID: checkRunID,
			CheckerTag: tag,
			LatencyMs:  clampIntRange(result.Initial.LatencyMs, -1, maxCheckLatencyMs),
			FailReason: stringValue(result.Initial.FailReason),
			CheckedAt:  checkedAt,
		}
		if idx, dup := initialIndex[nodeID]; dup {
			initialChecks[idx] = initial
		} else {
			initialIndex[nodeID] = len(initialChecks)
			initialChecks = append(initialChecks, initial)
		}

		if _, ok := seen[nodeID]; !ok {
			seen[nodeID] = struct{}{}
			nodeIDs = append(nodeIDs, nodeID)
		}

		if result.Deep != nil {
			d := result.Deep
			streamJSON := "{}"
			if d.Streaming != nil {
				if b, err := json.Marshal(d.Streaming); err == nil {
					streamJSON = string(b)
				} else {
					log.Warn().Err(err).Str("node_id", nodeID.String()).
						Msg("checker: streaming result not serializable; storing {}")
				}
			}
			metaJSON := "{}"
			if d.Metadata != nil {
				if b, err := json.Marshal(d.Metadata); err == nil {
					metaJSON = string(b)
				} else {
					log.Warn().Err(err).Str("node_id", nodeID.String()).
						Msg("checker: metadata not serializable; storing {}")
				}
			}
			speedKbps := 0
			if d.SpeedKbps != nil {
				speedKbps = *d.SpeedKbps
			}

			deep := model.NodeDeepCheck{
				NodeID:     nodeID,
				CheckRunID: checkRunID,
				CheckerTag: tag,
				Source:     "direct", // written only for nodes the checker actually measured
				// Preserve the checker timeout sentinel. Zero means a fast sample.
				AvgLatencyMs:    clampIntRange(d.AvgLatencyMs, -1, maxCheckLatencyMs),
				JitterMs:        clampIntRange(d.JitterMs, -1, maxCheckJitterMs),
				SpeedKbps:       clampIntRange(speedKbps, 0, maxCheckSpeedKbps),
				StreamingResult: streamJSON,
				Metadata:        metaJSON,
				CheckedAt:       checkedAt,
			}
			if idx, dup := deepIndex[nodeID]; dup {
				deepChecks[idx] = deep
			} else {
				deepIndex[nodeID] = len(deepChecks)
				deepChecks = append(deepChecks, deep)
			}

			if d.Region != nil {
				if region := normalizeRegionValue(*d.Region); region != "" {
					regionUpdates[nodeID] = region
					regionSources[nodeID] = normalizeRegionSource(d.RegionSource)
				}
			}
		}
	}
	return
}
