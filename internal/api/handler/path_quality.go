package handler

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/Eiyuuzaki/paily-on-nas/internal/distribution"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

var pathCapabilityNames = []string{
	"access-chatgpt", "access-netflix", "access-youtube", "layer-egress", "layer-tls443", "quic",
}

type pathQualityObservation struct {
	ObservedRuns       int       `gorm:"column:observed_runs"`
	PathKey            string    `gorm:"column:path_key"`
	AvgLatencyMs       int       `gorm:"column:avg_latency_ms"`
	JitterMs           int       `gorm:"column:jitter_ms"`
	CheckedAt          time.Time `gorm:"column:checked_at"`
	StreamingResult    string    `gorm:"column:streaming_result"`
	Metadata           string    `gorm:"column:metadata"`
	Protocol           string    `gorm:"column:protocol"`
	Region             string    `gorm:"column:region"`
	RegionSource       string    `gorm:"column:region_source"`
	EgressIP           string    `gorm:"column:egress_ip"`
	EgressProvider     string    `gorm:"column:egress_provider"`
	EgressASN          int64     `gorm:"column:egress_asn"`
	EgressASNOrg       string    `gorm:"column:egress_asn_org"`
	EgressObservedRuns int       `gorm:"column:egress_observed_runs"`
	FailReasonsJSON    string    `gorm:"column:fail_reasons_json"`
	Alive              bool      `gorm:"column:alive"`
}

type pathCapabilityCount struct {
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Unknown int `json:"unknown"`
}

type pathQualityItem struct {
	PathKey                string                         `json:"path_key"`
	Nodes                  int                            `json:"nodes"`
	Alive                  int                            `json:"alive"`
	AvgLatencyMs           *int                           `json:"avg_latency_ms"`
	P50LatencyMs           *int                           `json:"p50_latency_ms"`
	AvgJitterMs            *int                           `json:"avg_jitter_ms"`
	Protocols              []string                       `json:"protocols"`
	Regions                []string                       `json:"regions"`
	RegionSources          []string                       `json:"region_sources"`
	EgressIPs              []string                       `json:"egress_ips"`
	EgressProviders        []string                       `json:"egress_providers"`
	EgressASNs             []int64                        `json:"egress_asns"`
	EgressASNOrgs          []string                       `json:"egress_asn_orgs"`
	EgressObservedRuns     int                            `json:"egress_observed_runs"`
	EgressObservationNodes int                            `json:"egress_observation_nodes"`
	Capabilities           map[string]pathCapabilityCount `json:"capabilities"`
	FailReasons            map[string]int                 `json:"fail_reasons"`
	ShadowClass            string                         `json:"shadow_class"`
	ShadowReasons          []string                       `json:"shadow_reasons"`
	ObservedRuns           int                            `json:"observed_runs"`
	LastObserved           time.Time                      `json:"last_observed"`
	latencies              []int                          `json:"-"`
	latencyTotal           int64                          `json:"-"`
	jitterTotal            int64                          `json:"-"`
	jitterSamples          int                            `json:"-"`
}

// Coverage reports how much of the alive pool carries a data-path verdict.
//
// The number that matters is not "how many did this round probe" but "how many
// distributable nodes are still unproven". Sampling cannot cover a large egress
// group in one round, so a node can stay unverified for days while distribution
// keeps shipping it — measured 2026-12-05, 243 of 736 alive nodes had no verdict
// and 21 of the 100 distributed ones were among them.
//
// It also reports the gate that decides whether an unverified node is still
// allowed through (check_unverified_min_score_pct), so the page can say why a
// particular node is or is not being forced into the next round.
type coverageResponse struct {
	Alive int64 `json:"alive"`
	// Verified is retained for compatibility and means has-verdict coverage,
	// not success. New consumers should use has_verdict/passed.
	Verified        int64 `json:"verified"`
	Passed          int64 `json:"passed"`
	HasVerdict      int64 `json:"has_verdict"`
	Failed          int64 `json:"failed"`
	Unverified      int64 `json:"unverified"`
	UnverifiedHigh  int64 `json:"unverified_high"`
	UnverifiedScore int   `json:"unverified_min_score_pct"`
	CheckedLast24h  int64 `json:"checked_last_24h"`
	Distributable   int64 `json:"distributable"`
	// RecentRounds exposes the last few probe-set sizes so the page can show
	// whether coverage is climbing or stuck.
	RecentRounds []coverageRound `json:"recent_rounds"`
}

type coverageRound struct {
	RunID       string `json:"run_id"`
	Nodes       int    `json:"nodes"`
	CompletedAt string `json:"completed_at"`
}

// Coverage handles GET /api/v1/observability/path-coverage.
//
// One pass over the alive pool, joining each node to its newest deep check.
// Distributable mirrors the selector's region, score and path-verdict gates:
// nodes in the preferred regions are not subject to a score floor, everything
// else must clear dist_other_min_score, and a node whose latest verdict is
// path_ok=false is excluded while dist_require_path_ok is on — the same rule
// distribution applies (A-03). Two rules remain unmodelled rather than
// guessed: self-built sources may use a lower floor
// (dist_selfbuilt_min_score), and the checker has its own unverified-
// admission rule, exposed in the neighbouring columns.
func (h *PathQualityHandler) Coverage(c *gin.Context) {
	var resp coverageResponse

	common := distribution.CommonRegions()
	q := pathCoverageQuery(common, h.db.Dialector.Name())

	values, err := settings.Load(c.Request.Context(), h.db,
		"check_unverified_min_score_pct", "dist_other_min_score", "dist_require_path_ok")
	if err != nil {
		log.Error().Err(err).Msg("path coverage: settings query failed")
		response.InternalError(c, "failed to read coverage settings")
		return
	}
	minScore := values.Int("check_unverified_min_score_pct", 70)
	requirePathOK := values.Int("dist_require_path_ok", 1) != 0
	// The same knob the distributor applies to non-preferred regions (0.70 by
	// default). This page used to hardcode 35%, so moving the floor left the
	// number describing a rule nothing enforced.
	otherFloor, err := strconv.ParseFloat(strings.TrimSpace(values["dist_other_min_score"]), 64)
	if err != nil || math.IsNaN(otherFloor) || math.IsInf(otherFloor, 0) {
		otherFloor = distribution.DefaultOtherMinScore
	}
	otherFloorPct := otherFloor * 100

	// Scan into a flat row, not coverageResponse: GORM treats a struct field that
	// is a slice as a has-many association and fails with "define a valid foreign
	// key" before the query even runs.
	var row struct {
		Alive          int64 `gorm:"column:alive"`
		Passed         int64 `gorm:"column:passed"`
		HasVerdict     int64 `gorm:"column:has_verdict"`
		Failed         int64 `gorm:"column:failed"`
		Unverified     int64 `gorm:"column:unverified"`
		UnverifiedHigh int64 `gorm:"column:unverified_high"`
		CheckedLast24h int64 `gorm:"column:checked_last_24h"`
		Distributable  int64 `gorm:"column:distributable"`
	}
	cutoff := dbtime.Value(h.db, time.Now().UTC().Add(-24*time.Hour))
	verdictCutoff := dbtime.Value(h.db, time.Now().UTC().Add(-cache.PathVerdictMaxAge))
	args := pathCoverageArgs(common, minScore, otherFloorPct, requirePathOK, cutoff, verdictCutoff)
	if err := h.db.WithContext(c.Request.Context()).Raw(q, args...).Scan(&row).Error; err != nil {
		response.InternalError(c, "failed to compute path coverage")
		return
	}
	resp.Alive = row.Alive
	resp.Verified = row.HasVerdict
	resp.Passed = row.Passed
	resp.HasVerdict = row.HasVerdict
	resp.Failed = row.Failed
	resp.Unverified = row.Unverified
	resp.UnverifiedHigh = row.UnverifiedHigh
	resp.CheckedLast24h = row.CheckedLast24h
	resp.Distributable = row.Distributable
	resp.UnverifiedScore = minScore

	resp.RecentRounds = []coverageRound{}
	if err := h.db.WithContext(c.Request.Context()).Raw(`
SELECT CAST(id AS TEXT) AS run_id, node_count AS nodes, CAST(completed_at AS TEXT) AS completed_at
FROM checker_runs WHERE completed_at IS NOT NULL ORDER BY completed_at DESC LIMIT 6`).Scan(&resp.RecentRounds).Error; err != nil {
		log.Error().Err(err).Msg("path coverage: recent rounds query failed")
		response.InternalError(c, "failed to read recent rounds")
		return
	}

	c.JSON(http.StatusOK, resp)
}

// pathCoverageVerdictExpressions returns dialect-specific fragments that read
// the path_ok verdict from node_deep_checks.metadata inside the ranked CTE,
// where dc.metadata is in scope. verdict is the raw JSON value; verdict_type
// distinguishes real JSON booleans (SQLite json_type 'true'/'false',
// PostgreSQL jsonb_typeof 'boolean') from strings, numbers, JSON null and
// missing keys, so no non-boolean value can ever count as a verdict.
func pathCoverageVerdictExpressions(dialect string) (verdict, verdictType string) {
	if dialect == "sqlite" {
		safe := `CASE WHEN json_valid(dc.metadata) THEN dc.metadata ELSE '{}' END`
		verdict = `CASE WHEN json_valid(dc.metadata) THEN json_extract(dc.metadata, '$.path_ok') END`
		verdictType = `json_type(` + safe + `, '$.path_ok')`
		return
	}
	verdict = `paily_safe_jsonb(dc.metadata)->'path_ok'`
	verdictType = `jsonb_typeof(paily_safe_jsonb(dc.metadata)->'path_ok')`
	return
}

// pathCoverageVerdictPredicates returns the outer-query predicates for the
// same five verdict facts. They read only the v.* columns projected by the
// latest_verdict CTE — the outer FROM joins nodes n to latest v, where
// dc.metadata no longer exists, so any dc reference here fails on both
// dialects — and
// the SQLite and PostgreSQL branches agree on every row: only booleans in
// has_verdict / passed / failed, everything else unverified, only a measured
// false fails the path gate, and a node without a verdict stays unverified
// and not_failed.
func pathCoverageVerdictPredicates(dialect string) (hasVerdict, passed, failed, unverified, notFailed string) {
	if dialect == "sqlite" {
		hasVerdict = `v.verdict_type IN ('true', 'false')`
		passed = `v.verdict_type = 'true'`
		failed = `v.verdict_type = 'false'`
		unverified = `(v.verdict_type IS NULL OR v.verdict_type NOT IN ('true', 'false'))`
		notFailed = `(v.verdict_type IS NULL OR v.verdict_type <> 'false')`
		return
	}
	hasVerdict = `jsonb_typeof(v.verdict) = 'boolean'`
	passed = `v.verdict = 'true'::jsonb`
	failed = `v.verdict = 'false'::jsonb`
	unverified = `jsonb_typeof(v.verdict) IS DISTINCT FROM 'boolean'`
	notFailed = `v.verdict IS DISTINCT FROM 'false'::jsonb`
	return
}

// pathCoverageQuery keeps verdict absence distinct from measured failure:
// has_verdict counts every boolean verdict, passed only path_ok=true, and
// distributable drops path_ok=false while the path gate is on.
func pathCoverageQuery(common []string, dialect string) string {
	placeholders := make([]string, len(common))
	for i := range common {
		placeholders[i] = "?"
	}
	verdict, verdictType := pathCoverageVerdictExpressions(dialect)
	hasVerdict, passed, failed, unverified, notFailed := pathCoverageVerdictPredicates(dialect)
	checked := dbtime.ColumnSQL(dialect, "dc.checked_at")
	// The verdict comes from the latest row that CARRIES one, within
	// cache.PathVerdictMaxAge — the same row and window distribution's
	// rebuild reads (reaudit5 M4). Ranking only the latest deep row made
	// coverage call a node unverified while distribution was still
	// excluding it on an older path_ok=false (or the reverse once that
	// verdict expired). checked_last_24h still dates the latest row of
	// any kind, hence the separate ranked CTE.
	return fmt.Sprintf(`
WITH ranked AS (
	SELECT dc.node_id, %s AS checked_at,
	       ROW_NUMBER() OVER (
		PARTITION BY dc.node_id
		ORDER BY %s DESC, dc.id DESC
	) AS rn
	FROM node_deep_checks dc
	WHERE dc.source = 'direct'
),
latest AS (
	SELECT node_id, checked_at
	FROM ranked
	WHERE rn = 1
),
ranked_verdict AS (
	SELECT dc.node_id, %s AS checked_at, %s AS verdict, %s AS verdict_type,
	       ROW_NUMBER() OVER (
		PARTITION BY dc.node_id
		ORDER BY %s DESC, dc.id DESC
	) AS rn
	FROM node_deep_checks dc
	WHERE dc.source = 'direct' AND %s AND %s > ?
),
latest_verdict AS (
	SELECT node_id, checked_at, verdict, verdict_type
	FROM ranked_verdict
	WHERE rn = 1
)
SELECT
	COUNT(*) AS alive,
	COALESCE(SUM(CASE WHEN %s THEN 1 ELSE 0 END), 0) AS passed,
	COALESCE(SUM(CASE WHEN %s THEN 1 ELSE 0 END), 0) AS has_verdict,
	COALESCE(SUM(CASE WHEN %s THEN 1 ELSE 0 END), 0) AS failed,
	COALESCE(SUM(CASE WHEN %s THEN 1 ELSE 0 END), 0) AS unverified,
	COALESCE(SUM(CASE WHEN %s AND ? AND n.score * 100 >= ? THEN 1 ELSE 0 END), 0) AS unverified_high,
	COALESCE(SUM(CASE WHEN l.checked_at > ? THEN 1 ELSE 0 END), 0) AS checked_last_24h,
	COALESCE(SUM(CASE
		WHEN COALESCE(n.region, '') <> ''
			AND (upper(n.region) IN (%s) OR n.score * 100 >= ?)
			AND (NOT ? OR %s)
		THEN 1 ELSE 0
	END), 0) AS distributable
FROM nodes n
LEFT JOIN latest l ON l.node_id = n.id
LEFT JOIN latest_verdict v ON v.node_id = n.id
WHERE n.alive AND n.archived_at IS NULL`,
		checked, checked,
		checked, verdict, verdictType, checked,
		verdictBooleanPredicate(dialect, verdict, verdictType), checked,
		passed, hasVerdict, failed, unverified, unverified,
		strings.Join(placeholders, ","), notFailed)
}

// verdictBooleanPredicate filters ranked_verdict rows to real JSON booleans
// BEFORE ranking, so rn=1 is the latest verdict row, not the latest row
// that happens to carry one. It inlines the dc.metadata expressions
// because WHERE cannot reference the CTE's projected aliases.
func verdictBooleanPredicate(dialect, verdict, verdictType string) string {
	if dialect == "sqlite" {
		return verdictType + ` IN ('true', 'false')`
	}
	return `jsonb_typeof(` + verdict + `) = 'boolean'`
}

func pathCoverageArgs(common []string, minScore int, otherFloorPct float64, requirePathOK bool, cutoff24h, verdictCutoff any) []any {
	args := make([]any, 0, 6+len(common))
	args = append(args, verdictCutoff, minScore > 0, minScore, cutoff24h)
	for _, region := range common {
		args = append(args, region)
	}
	return append(args, otherFloorPct, requirePathOK)
}

// PathQuality returns latest-per-node path observations from the selected window.
// It is read-only and deliberately does not produce routing decisions.
type PathQualityHandler struct{ db *gorm.DB }

func NewPathQualityHandler(db *gorm.DB) *PathQualityHandler { return &PathQualityHandler{db: db} }

// pathQualityQuery returns the PathQuality observation query for the active
// dialect. Both forms keep the same output columns, the same four cutoff
// parameters (run_counts, egress_counts, latest, failure_counts) and the
// same "latest" definition (checked_at DESC, id DESC). SQLite reads metadata
// as TEXT via json_extract guarded by json_valid; PostgreSQL keeps
// paily_safe_jsonb.
func pathQualityQuery(dialect string) string {
	if dialect == "sqlite" {
		checked := dbtime.ColumnSQL(dialect, "checked_at")
		return `
WITH run_counts AS (
    SELECT json_extract(metadata, '$.path_key') AS path_key, COUNT(DISTINCT check_run_id) AS observed_runs
    FROM node_deep_checks
    WHERE ` + checked + ` >= ? AND CASE WHEN json_valid(metadata) THEN json_type(metadata, '$.path_key') = 'text' AND NULLIF(json_extract(metadata, '$.path_key'), '') IS NOT NULL END
    GROUP BY json_extract(metadata, '$.path_key')
), egress_counts AS (
    SELECT json_extract(metadata, '$.path_key') AS path_key, COUNT(DISTINCT check_run_id) AS egress_observed_runs
    FROM node_deep_checks
    WHERE ` + checked + ` >= ?
      AND CASE WHEN json_valid(metadata) THEN json_type(metadata, '$.path_key') = 'text'
           AND NULLIF(json_extract(metadata, '$.path_key'), '') IS NOT NULL
           AND json_extract(metadata, '$.region_source') = 'native_egress'
           AND json_type(metadata, '$.egress_ip') IS NOT NULL
           AND NULLIF(json_extract(metadata, '$.egress_ip'), '') IS NOT NULL END
    GROUP BY json_extract(metadata, '$.path_key')
), ranked AS (
    SELECT node_id, avg_latency_ms, jitter_ms, checked_at,
           streaming_result, metadata, json_extract(metadata, '$.path_key') AS path_key,
           ROW_NUMBER() OVER (PARTITION BY node_id ORDER BY ` + checked + ` DESC, id DESC) AS rn
    FROM node_deep_checks
    -- Non-empty string path_key is required HERE, before ranking: an
    -- empty/null/non-string latest row otherwise wins rn=1 and is then
    -- dropped by the outer path_key<>'' filter, shadowing the node's
    -- older valid observation (R11 B-7).
    WHERE ` + checked + ` >= ? AND CASE WHEN json_valid(metadata) THEN json_type(metadata, '$.path_key') = 'text' AND NULLIF(json_extract(metadata, '$.path_key'), '') IS NOT NULL END
), latest AS (
    SELECT node_id, avg_latency_ms, jitter_ms, checked_at, streaming_result, metadata, path_key
    FROM ranked WHERE rn = 1
), failure_counts AS (
    SELECT nic.node_id, json_group_object(nic.reason, nic.reason_count) AS fail_reasons_json
    FROM (
        SELECT node_id, COALESCE(NULLIF(fail_reason, ''), 'unknown') AS reason, COUNT(*) AS reason_count
        FROM node_initial_checks WHERE ` + checked + ` >= ? AND latency_ms = -1
        GROUP BY node_id, COALESCE(NULLIF(fail_reason, ''), 'unknown')
    ) nic GROUP BY nic.node_id
)
SELECT latest.path_key, COALESCE(run_counts.observed_runs, 0) AS observed_runs, COALESCE(egress_counts.egress_observed_runs, 0) AS egress_observed_runs, latest.avg_latency_ms, latest.jitter_ms, latest.checked_at,
       latest.streaming_result, COALESCE(failure_counts.fail_reasons_json, '{}') AS fail_reasons_json, n.protocol,
       COALESCE(NULLIF(json_extract(latest.metadata, '$.region'), ''), '') AS region,
       COALESCE(NULLIF(json_extract(latest.metadata, '$.region_source'), ''), 'unknown') AS region_source,
       COALESCE(json_extract(latest.metadata, '$.egress_ip'), '') AS egress_ip,
       COALESCE(json_extract(latest.metadata, '$.egress_probe_provider'), '') AS egress_provider,
       CASE WHEN json_extract(latest.metadata, '$.egress_asn') NOT GLOB '*[^0-9]*'
                 AND length(json_extract(latest.metadata, '$.egress_asn')) BETWEEN 1 AND 10
            THEN CAST(json_extract(latest.metadata, '$.egress_asn') AS INTEGER) ELSE 0 END AS egress_asn,
       COALESCE(json_extract(latest.metadata, '$.egress_asn_org'), '') AS egress_asn_org, n.alive
FROM latest JOIN nodes n ON n.id = latest.node_id
LEFT JOIN run_counts ON run_counts.path_key = latest.path_key
LEFT JOIN egress_counts ON egress_counts.path_key = latest.path_key
LEFT JOIN failure_counts ON failure_counts.node_id = latest.node_id
WHERE n.archived_at IS NULL AND latest.path_key <> ''
ORDER BY ` + dbtime.ColumnSQL(dialect, "latest.checked_at") + ` DESC
`
	}
	return `
WITH run_counts AS (
    SELECT paily_safe_jsonb(metadata)->>'path_key' AS path_key, COUNT(DISTINCT check_run_id) AS observed_runs
    FROM node_deep_checks WHERE checked_at >= ? AND jsonb_typeof(paily_safe_jsonb(metadata)->'path_key') = 'string' AND NULLIF(paily_safe_jsonb(metadata)->>'path_key', '') IS NOT NULL
    GROUP BY paily_safe_jsonb(metadata)->>'path_key'
), egress_counts AS (
    SELECT paily_safe_jsonb(metadata)->>'path_key' AS path_key, COUNT(DISTINCT check_run_id) AS egress_observed_runs
    FROM node_deep_checks
    WHERE checked_at >= ?
      AND jsonb_typeof(paily_safe_jsonb(metadata)->'path_key') = 'string'
      AND NULLIF(paily_safe_jsonb(metadata)->>'path_key', '') IS NOT NULL
      AND paily_safe_jsonb(metadata)->>'region_source' = 'native_egress'
      AND jsonb_exists(paily_safe_jsonb(metadata), 'egress_ip')
      AND NULLIF(paily_safe_jsonb(metadata)->>'egress_ip', '') IS NOT NULL
    GROUP BY paily_safe_jsonb(metadata)->>'path_key'
), ranked AS (
    SELECT node_id, avg_latency_ms, jitter_ms, checked_at,
           streaming_result, paily_safe_jsonb(metadata) AS metadata, paily_safe_jsonb(metadata)->>'path_key' AS path_key,
           ROW_NUMBER() OVER (PARTITION BY node_id ORDER BY checked_at DESC, id DESC) AS rn
    FROM node_deep_checks
    -- Same R11 B-7 guard as the SQLite form: jsonb_exists is true for a
    -- JSON-null path_key, so existence alone let an empty latest row
    -- shadow the older valid observation.
    WHERE checked_at >= ?
      AND jsonb_typeof(paily_safe_jsonb(metadata)->'path_key') = 'string'
      AND NULLIF(paily_safe_jsonb(metadata)->>'path_key', '') IS NOT NULL
), latest AS (
    SELECT node_id, avg_latency_ms, jitter_ms, checked_at, streaming_result, metadata, path_key
    FROM ranked WHERE rn = 1
), failure_counts AS (
    SELECT nic.node_id, jsonb_object_agg(nic.reason, nic.reason_count) AS fail_reasons_json
    FROM (
        SELECT node_id, COALESCE(NULLIF(fail_reason, ''), 'unknown') AS reason, COUNT(*) AS reason_count
        FROM node_initial_checks WHERE checked_at >= ? AND latency_ms = -1
        GROUP BY node_id, COALESCE(NULLIF(fail_reason, ''), 'unknown')
    ) nic GROUP BY nic.node_id
)
SELECT latest.path_key, COALESCE(run_counts.observed_runs, 0) AS observed_runs, COALESCE(egress_counts.egress_observed_runs, 0) AS egress_observed_runs, latest.avg_latency_ms, latest.jitter_ms, latest.checked_at,
       latest.streaming_result, COALESCE(failure_counts.fail_reasons_json, '{}'::jsonb)::text AS fail_reasons_json, n.protocol,
       COALESCE(NULLIF(latest.metadata->>'region', ''), '') AS region,
       COALESCE(NULLIF(latest.metadata->>'region_source', ''), 'unknown') AS region_source,
       COALESCE(latest.metadata->>'egress_ip', '') AS egress_ip,
       COALESCE(latest.metadata->>'egress_probe_provider', '') AS egress_provider,
       CASE WHEN latest.metadata->>'egress_asn' ~ '^[0-9]{1,10}$' THEN (latest.metadata->>'egress_asn')::bigint ELSE 0 END AS egress_asn,
       COALESCE(latest.metadata->>'egress_asn_org', '') AS egress_asn_org, n.alive
FROM latest JOIN nodes n ON n.id = latest.node_id
LEFT JOIN run_counts ON run_counts.path_key = latest.path_key
LEFT JOIN egress_counts ON egress_counts.path_key = latest.path_key
LEFT JOIN failure_counts ON failure_counts.node_id = latest.node_id
WHERE n.archived_at IS NULL AND latest.path_key <> ''
ORDER BY latest.checked_at DESC
`
}

func (h *PathQualityHandler) Get(c *gin.Context) {
	hours := 168
	if raw := c.Query("hours"); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value >= 24 && value <= 720 {
			hours = value
		}
	}
	cutoff := dbtime.Value(h.db, time.Now().UTC().Add(-time.Duration(hours)*time.Hour))
	query := pathQualityQuery(h.db.Dialector.Name())
	var observations []pathQualityObservation
	if err := h.db.WithContext(c.Request.Context()).Raw(query, cutoff, cutoff, cutoff, cutoff).Scan(&observations).Error; err != nil {
		log.Error().Err(err).Msg("path quality query failed")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "path quality query failed"})
		return
	}
	groups := aggregatePathQuality(observations)
	shadowCounts := map[string]int{"production_candidate": 0, "standby_candidate": 0, "observation_only": 0}
	for _, group := range groups {
		shadowCounts[group.ShadowClass]++
	}
	c.JSON(http.StatusOK, gin.H{
		"identity_kind":                 "ingress_fingerprint",
		"window_hours":                  hours,
		"total_paths":                   len(groups),
		"total_nodes":                   len(observations),
		"shadow_counts":                 shadowCounts,
		"routing_changed":               false,
		"stable_for_scheduling":         stableForScheduling(groups),
		"stable_for_scheduling_reasons": schedulingReadinessReasons(groups),
		"paths":                         groups,
	})
}

func aggregatePathQuality(observations []pathQualityObservation) []pathQualityItem {
	byKey := make(map[string]*pathQualityItem)
	for _, observation := range observations {
		item := byKey[observation.PathKey]
		if item == nil {
			item = &pathQualityItem{PathKey: observation.PathKey, Capabilities: make(map[string]pathCapabilityCount), FailReasons: make(map[string]int)}
			byKey[observation.PathKey] = item
		}
		item.Nodes++
		if observation.ObservedRuns > item.ObservedRuns {
			item.ObservedRuns = observation.ObservedRuns
		}
		if observation.Alive {
			item.Alive++
		}
		if observation.AvgLatencyMs >= 0 {
			item.latencies = append(item.latencies, observation.AvgLatencyMs)
			item.latencyTotal += int64(observation.AvgLatencyMs)
		}
		if observation.JitterMs >= 0 {
			item.jitterTotal += int64(observation.JitterMs)
			item.jitterSamples++
		}
		var failures map[string]int
		if err := json.Unmarshal([]byte(observation.FailReasonsJSON), &failures); err == nil {
			for reason, count := range failures {
				item.FailReasons[reason] += count
			}
		} else {
			log.Warn().Err(err).Str("path_key", observation.PathKey).
				Msg("path quality: fail reasons not parseable; omitting")
		}
		if observation.CheckedAt.After(item.LastObserved) {
			item.LastObserved = observation.CheckedAt
		}
		item.Protocols = appendUnique(item.Protocols, observation.Protocol)
		item.Regions = appendUnique(item.Regions, observation.Region)
		item.RegionSources = appendUnique(item.RegionSources, observation.RegionSource)
		if observation.RegionSource == "native_egress" && observation.EgressIP != "" {
			item.EgressObservationNodes++
			if observation.EgressObservedRuns > item.EgressObservedRuns {
				item.EgressObservedRuns = observation.EgressObservedRuns
			}
			item.EgressIPs = appendUnique(item.EgressIPs, observation.EgressIP)
			item.EgressProviders = appendUnique(item.EgressProviders, observation.EgressProvider)
			if observation.EgressASN > 0 {
				item.EgressASNs = appendUniqueInt64(item.EgressASNs, observation.EgressASN)
			}
			item.EgressASNOrgs = appendUnique(item.EgressASNOrgs, observation.EgressASNOrg)
		}
		var streaming map[string]*bool
		if json.Unmarshal([]byte(observation.StreamingResult), &streaming) == nil {
			for name, passed := range streaming {
				if passed == nil {
					continue
				}
				count := item.Capabilities[name]
				if *passed {
					count.Passed++
				} else {
					count.Failed++
				}
				item.Capabilities[name] = count
			}
		}
	}
	out := make([]pathQualityItem, 0, len(byKey))
	for _, item := range byKey {
		if len(item.latencies) > 0 {
			sort.Ints(item.latencies)
			avg := int(item.latencyTotal / int64(len(item.latencies)))
			p50 := item.latencies[(len(item.latencies)-1)/2]
			item.AvgLatencyMs, item.P50LatencyMs = &avg, &p50
		}
		// Denominator is the valid-sample count: the -1 "no sample"
		// sentinel must not dilute the average, and an all-sentinel group
		// reports "unmeasured" (nil), not 0 (verify 7-2).
		if item.jitterSamples > 0 {
			avg := int(item.jitterTotal / int64(item.jitterSamples))
			item.AvgJitterMs = &avg
		}
		for _, name := range pathCapabilityNames {
			count := item.Capabilities[name]
			tested := count.Passed + count.Failed
			count.Unknown = item.Nodes - tested
			item.Capabilities[name] = count
		}
		item.ShadowClass, item.ShadowReasons = classifyShadow(item)
		sort.Strings(item.Protocols)
		sort.Strings(item.Regions)
		sort.Strings(item.RegionSources)
		out = append(out, *item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Nodes != out[j].Nodes {
			return out[i].Nodes > out[j].Nodes
		}
		if out[i].Alive != out[j].Alive {
			return out[i].Alive > out[j].Alive
		}
		return out[i].PathKey < out[j].PathKey
	})
	return out
}

func stableForScheduling(groups []pathQualityItem) bool {
	return len(schedulingReadinessReasons(groups)) == 0
}

func schedulingReadinessReasons(groups []pathQualityItem) []string {
	reasons := []string{}
	if len(groups) == 0 {
		return []string{"no_observations"}
	}
	production := 0
	for _, group := range groups {
		if group.ShadowClass != "production_candidate" {
			// Deliberately no production++ here. Counting a non-production group as
			// production made the "no_production_candidates" reason below
			// unreachable: an all-observation set reported only
			// "non_production_groups_present" and hid the more fundamental fact
			// that there was no usable path at all.
			reasons = appendUnique(reasons, "non_production_groups_present")
			continue
		}
		production++
		if group.EgressObservedRuns < 3 {
			reasons = appendUnique(reasons, "egress_runs_below_3")
		}
		if group.EgressObservationNodes < group.Nodes {
			reasons = appendUnique(reasons, "egress_node_coverage_incomplete")
		}
	}
	if production == 0 {
		reasons = appendUnique(reasons, "no_production_candidates")
	}
	return reasons
}

func hasTrustedRegionEvidence(sources []string) bool {
	if len(sources) == 0 {
		return false
	}
	for _, source := range sources {
		switch source {
		case "native_egress", "legacy_egress":
		default:
			return false
		}
	}
	return true
}

func classifyShadow(item *pathQualityItem) (string, []string) {
	reasons := make([]string, 0, 4)
	if item.Nodes == 0 {
		return "observation_only", []string{"no_nodes"}
	}
	aliveRatio := float64(item.Alive) / float64(item.Nodes)
	if aliveRatio < 0.5 {
		reasons = append(reasons, "alive_ratio_below_50pct")
	}
	if item.AvgLatencyMs == nil {
		reasons = append(reasons, "no_latency_sample")
	} else if *item.AvgLatencyMs > 1500 {
		reasons = append(reasons, "avg_latency_over_1500ms")
	}
	chat := item.Capabilities["access-chatgpt"]
	if chat.Failed > 0 {
		reasons = append(reasons, "chatgpt_failures_observed")
	}
	if chat.Unknown > 0 {
		reasons = append(reasons, "chatgpt_unmeasured")
	}
	if !hasTrustedRegionEvidence(item.RegionSources) {
		reasons = append(reasons, "region_evidence_untrusted")
	}
	if item.ObservedRuns < 3 {
		reasons = append(reasons, "fewer_than_3_checker_runs")
	}
	if len(reasons) == 0 && aliveRatio == 1 && item.AvgLatencyMs != nil && *item.AvgLatencyMs <= 1500 && chat.Failed == 0 && chat.Unknown == 0 {
		return "production_candidate", reasons
	}
	if aliveRatio >= 0.5 && item.AvgLatencyMs != nil && *item.AvgLatencyMs <= 3000 {
		return "standby_candidate", reasons
	}
	return "observation_only", reasons
}

func appendUniqueInt64(values []int64, value int64) []int64 {
	if value == 0 {
		return values
	}
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func appendUnique(values []string, value string) []string {
	if value == "" {
		return values
	}
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}
