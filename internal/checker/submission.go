package checker

import (
	"encoding/json"
	"errors"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/checkqueue"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Decode required numeric fields as pointers. Zero is a valid observation;
// an absent measurement must not become one or cast an extra vote.
func decodeResults(body []byte) (api.CheckResultsRequest, error) {
	var wire struct {
		Results []struct {
			NodeID    uuid.UUID  `json:"node_id"`
			CheckedAt *time.Time `json:"checked_at"`
			Initial   struct {
				Latency    *int    `json:"latency_ms"`
				FailReason *string `json:"fail_reason"`
			} `json:"initial"`
			Deep *struct {
				api.CheckDeepResult
				Latency *int `json:"avg_latency_ms"`
				Jitter  *int `json:"jitter_ms"`
			} `json:"deep"`
		} `json:"results"`
	}
	var out api.CheckResultsRequest
	if err := json.Unmarshal(body, &wire); err != nil {
		return out, err
	}
	if wire.Results == nil {
		return out, errors.New("missing results")
	}
	if len(wire.Results) > maxResultsPerPost {
		return out, errTooManyResults
	}
	out.Results = make([]api.CheckResult, len(wire.Results))
	seen := make(map[uuid.UUID]struct{}, len(wire.Results))
	for i, v := range wire.Results {
		if _, dup := seen[v.NodeID]; dup || v.NodeID == uuid.Nil || v.Initial.Latency == nil {
			return out, errors.New("invalid node or initial result")
		}
		seen[v.NodeID] = struct{}{}
		r := &out.Results[i]
		r.NodeId = v.NodeID
		r.CheckedAt = v.CheckedAt
		r.Initial = api.CheckInitialResult{LatencyMs: *v.Initial.Latency, FailReason: v.Initial.FailReason}
		if deep := v.Deep; deep != nil {
			if deep.Latency == nil || deep.Jitter == nil {
				return out, errors.New("incomplete deep result")
			}
			r.Deep = &deep.CheckDeepResult
			r.Deep.AvgLatencyMs = *deep.Latency
			r.Deep.JitterMs = *deep.Jitter
		}
	}
	return out, nil
}

var errTooManyResults = errors.New("too many results in one submission")

func (d *batchDeduper) Recent(key [32]byte, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	at, ok := d.seen[key]
	return ok && now.Sub(at) < duplicateBatchTTL
}

// Work, observations and acknowledgement are one commit. A superseded
// claimant cannot insert a second set of observations or delete new work.
func persistRound(db *gorm.DB, run model.CheckerRun, initial []model.NodeInitialCheck, deep []model.NodeDeepCheck, work model.CheckWork, urgent bool) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&run).Error; err != nil {
			return err
		}
		if err := tx.CreateInBatches(initial, 500).Error; err != nil {
			return err
		}
		if len(deep) > 0 {
			if err := tx.CreateInBatches(deep, 500).Error; err != nil {
				return err
			}
		}
		if urgent {
			ids := make([]uuid.UUID, len(initial))
			for i := range initial {
				ids[i] = initial[i].NodeID
			}
			if err := checkqueue.Acknowledge(tx, run.CheckerTag, run.ID, ids); err != nil {
				return err
			}
		}
		return tx.Create(&work).Error
	})
}
