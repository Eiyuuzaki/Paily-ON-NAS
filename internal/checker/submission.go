package checker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/checkqueue"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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

// resultsHash identifies submitted content independently of result order
// (P2-2): results are sorted by node id (decodeResults rejects duplicate
// ids within one submission, so the key is unique) and encoded through a
// canonical struct whose pointer fields are normalized to the values
// buildCheckRecords stores (nil string -> "", nil speed -> 0, nil
// streaming/metadata -> "{}"), so a retry that differs only in
// nil-vs-empty representation still hashes identically. Measurement values
// are hashed as submitted, not clamped: the hash names the submitted
// content. encoding/json sorts string map keys, so streaming/metadata map
// order cannot leak into the hash.
func resultsHash(results []api.CheckResult) string {
	type canonicalResult struct {
		NodeID       string `json:"node_id"`
		CheckedAtSet bool   `json:"checked_at_set"`
		CheckedAt    string `json:"checked_at"`
		LatencyMs    int    `json:"latency_ms"`
		FailReason   string `json:"fail_reason"`
		DeepPresent  bool   `json:"deep_present"`
		AvgLatencyMs int    `json:"avg_latency_ms"`
		JitterMs     int    `json:"jitter_ms"`
		SpeedKbps    int    `json:"speed_kbps"`
		Region       string `json:"region"`
		RegionSource string `json:"region_source"`
		Streaming    string `json:"streaming"`
		Metadata     string `json:"metadata"`
	}

	ordered := append([]api.CheckResult(nil), results...)
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].NodeId.String() < ordered[j].NodeId.String()
	})

	canonical := make([]canonicalResult, 0, len(ordered))
	for _, result := range ordered {
		entry := canonicalResult{
			NodeID:     result.NodeId.String(),
			LatencyMs:  result.Initial.LatencyMs,
			FailReason: stringValue(result.Initial.FailReason),
			Streaming:  "{}",
			Metadata:   "{}",
		}
		if result.CheckedAt != nil {
			entry.CheckedAtSet = true
			entry.CheckedAt = result.CheckedAt.UTC().Format(time.RFC3339Nano)
		}
		if result.Deep != nil {
			deep := result.Deep
			entry.DeepPresent = true
			entry.AvgLatencyMs = deep.AvgLatencyMs
			entry.JitterMs = deep.JitterMs
			if deep.SpeedKbps != nil {
				entry.SpeedKbps = *deep.SpeedKbps
			}
			entry.Region = stringValue(deep.Region)
			entry.RegionSource = stringValue(deep.RegionSource)
			if deep.Streaming != nil {
				if b, err := json.Marshal(deep.Streaming); err == nil {
					entry.Streaming = string(b)
				}
			}
			if deep.Metadata != nil {
				if b, err := json.Marshal(deep.Metadata); err == nil {
					entry.Metadata = string(b)
				}
			}
		}
		canonical = append(canonical, entry)
	}

	// Total order over the canonical encoding itself: duplicate node
	// ids (rejected upstream today) still hash order-independently.
	sort.Slice(canonical, func(i, j int) bool {
		a, _ := json.Marshal(canonical[i])
		b, _ := json.Marshal(canonical[j])
		return string(a) < string(b)
	})
	// Marshal cannot fail on this all-plain-fields struct.
	encoded, _ := json.Marshal(canonical)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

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
		ids := persistNodeIDs(initial, deep)
		known := make(map[uuid.UUID]struct{}, len(ids))
		if len(ids) > 0 {
			// Astra-05: recheck existence under lock inside the write
			// transaction, closing the deletion window between onlyKnownNodes
			// discovery and the inserts. KEY SHARE conflicts with node
			// Delete's FOR UPDATE, so deleted nodes are absent from known or
			// deletion waits for this transaction to finish.
			for _, batch := range chunkUUIDs(ids, 5000) {
				var found []uuid.UUID
				// Start each batch with a fresh statement. Reusing a derived
				// GORM query can accumulate WHERE clauses across batches.
				lock := tx.Session(&gorm.Session{NewDB: true})
				if tx.Dialector.Name() == "postgres" {
					lock = lock.Clauses(clause.Locking{Strength: "KEY SHARE"})
				}
				if err := lock.Model(&model.Node{}).
					Select("id").
					Where("id IN ?", batch).
					Order("id").
					Pluck("id", &found).Error; err != nil {
					return err
				}
				for _, id := range found {
					known[id] = struct{}{}
				}
			}
		}

		initial, deep = filterPersistChecks(initial, deep, known)
		run.NodeCount = len(initial)

		if err := tx.Create(&run).Error; err != nil {
			return err
		}
		if len(initial) > 0 {
			if err := tx.CreateInBatches(initial, 500).Error; err != nil {
				return err
			}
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
			if len(ids) > 0 {
				if err := checkqueue.Acknowledge(tx, run.CheckerTag, run.ID, ids); err != nil {
					return err
				}
			} else if err := checkqueue.AcknowledgeRun(tx, run.CheckerTag, run.ID); err != nil {
				// Empty / all-unknown urgent round: record the run (done
				// above) and release the lease now (R13/A-6).
				return err
			}
		}
		return tx.Create(&work).Error
	})
}

func persistNodeIDs(initial []model.NodeInitialCheck, deep []model.NodeDeepCheck) []uuid.UUID {
	seen := make(map[uuid.UUID]struct{}, len(initial)+len(deep))
	ids := make([]uuid.UUID, 0, len(initial)+len(deep))
	for _, row := range initial {
		if _, ok := seen[row.NodeID]; ok {
			continue
		}
		seen[row.NodeID] = struct{}{}
		ids = append(ids, row.NodeID)
	}
	for _, row := range deep {
		if _, ok := seen[row.NodeID]; ok {
			continue
		}
		seen[row.NodeID] = struct{}{}
		ids = append(ids, row.NodeID)
	}
	sort.Slice(ids, func(i, j int) bool {
		return ids[i].String() < ids[j].String()
	})
	return ids
}

func filterPersistChecks(initial []model.NodeInitialCheck, deep []model.NodeDeepCheck, known map[uuid.UUID]struct{}) ([]model.NodeInitialCheck, []model.NodeDeepCheck) {
	keptInitial := make([]model.NodeInitialCheck, 0, len(initial))
	for _, row := range initial {
		if _, ok := known[row.NodeID]; ok {
			keptInitial = append(keptInitial, row)
		}
	}

	keptDeep := make([]model.NodeDeepCheck, 0, len(deep))
	for _, row := range deep {
		if _, ok := known[row.NodeID]; ok {
			keptDeep = append(keptDeep, row)
		}
	}
	return keptInitial, keptDeep
}
