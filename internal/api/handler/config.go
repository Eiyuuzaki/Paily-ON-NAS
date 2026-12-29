package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/Eiyuuzaki/paily-on-nas/internal/naming"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/Eiyuuzaki/paily-on-nas/internal/scoring"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// numericConfigRules bounds the config keys that drive a duration or a
// cleanup cutoff. Both failure modes are silent until they hurt:
//
//   - a NEGATIVE window moves the cutoff into the FUTURE (now.AddDate(0,0,-(-5))
//     is five days ahead), so the next prune deletes the entire table;
//   - a NON-POSITIVE cleanup interval panics time.NewTicker, and it is called
//     from a background goroutine with no recover, so the whole process dies.
//
// allowZero is true where 0 is the documented way to disable a rule.
var numericConfigRules = []struct {
	key       string
	allowZero bool
}{
	{"cleanup_interval_minutes", false},
	{"fetch_history_window_days", true},
	{"fetch_dead_window_days", true},
	{"check_run_history_days", true},
	{"node_dead_window_days", true},
	{"node_never_alive_retention_days", true},
	{"node_dead_retention_days", true},
	{"node_exhausted_archive_hours", true},
	{"node_never_alive_min_checks", true},
	{"node_exhausted_min_checks", true},
	// 0 disables the stale-node gate; the other two are counts, where 0 is a
	// meaningful (if useless) threshold. All three feed integer readers that
	// would otherwise fall back to a default on a negative or unparsable value
	// without telling the operator.
	{"node_max_stale_hours", true},
	{"cf_account_min_alive", true},
	{"cf_per_worker_max", true},
	{"node_alive_check_window_minutes", true},
	{"node_alive_sparse_hours", true},
	{"check_speed_refresh_hours", true},
	{"check_speed_group_top", true},
	{"check_unverified_min_score_pct", true},
	{"check_rep_per_server", false},
	{"check_rep_min_group", true},
	{"check_dead_proof_rounds", false},
	{"check_dead_probation_hours", true},
	{"check_explore_slots", true},
}

// validateNumericConfigs rejects unparsable, negative, or (where required)
// non-positive values for the keys in numericConfigRules. Only keys present in
// the request are checked; untouched keys keep whatever the DB already holds.
func validateNumericConfigs(incoming map[string]string) error {
	for _, rule := range numericConfigRules {
		v, present := incoming[rule.key]
		if !present {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("config %q must be an integer, got %q", rule.key, v)
		}
		if !settings.ValidLimit(rule.key, n) || (rule.key == "check_unverified_min_score_pct" && n > 100) {
			return fmt.Errorf("config %q is outside its allowed range", rule.key)
		}
		if !rule.allowZero && n == 0 {
			return fmt.Errorf("config %q must be greater than zero", rule.key)
		}
	}
	return nil
}

// validateDistConfigs bounds the dist_* distribution knobs (reaudit5 L3).
// They used to bypass numeric validation entirely: a negative
// dist_profile_update_interval went into the response header verbatim,
// score floors outside [0,1] were silently clamped (so -1 read as "set"
// but behaved as 0 = admit everything), and boolean keys written as
// "true" parse-failed into their defaults. Only keys present in the
// request are checked; legacy rows keep runtime clamping as backstop.
// dist_max_nodes=0 remains the documented "no cap" spelling.
func validateDistConfigs(incoming map[string]string) error {
	intKeys := map[string][2]int{ // key -> [min, max]
		"dist_max_nodes":               {0, 100000},
		"dist_profile_update_interval": {1, 24 * 365},
		"dist_region_other_max":        {0, 100000},
		"dist_per_path_max":            {0, 100000},
	}
	for key, bounds := range intKeys {
		raw, present := incoming[key]
		if !present || strings.TrimSpace(raw) == "" {
			// Empty means "clear back to default" (the panel submits
			// every field, blank ones included); runtime cfgInt falls
			// back to the default for an empty row (cross-review L9).
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < bounds[0] || n > bounds[1] {
			return fmt.Errorf("config %q must be an integer between %d and %d", key, bounds[0], bounds[1])
		}
	}
	for _, key := range []string{"dist_other_min_score", "dist_other_fallback_min", "dist_selfbuilt_min_score"} {
		raw, present := incoming[key]
		if !present || strings.TrimSpace(raw) == "" {
			continue
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 1 {
			return fmt.Errorf("config %q must be a finite number between 0 and 1", key)
		}
	}
	for _, key := range []string{
		"dist_allow_paid_selfsigned", "dist_allow_plaintext", "dist_dedupe_same_server",
		"dist_require_ipv4", "dist_require_path_ok",
	} {
		raw, present := incoming[key]
		if !present || strings.TrimSpace(raw) == "" {
			continue
		}
		// Tolerant boolean spellings (cross-review L9): hand-edited rows
		// and other tools write yes/no/on/off; cfgInt reads the same set
		// at runtime, so validation must not reject what runtime honours.
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "0", "1", "true", "false", "yes", "no", "on", "off":
		default:
			return fmt.Errorf("config %q must be a boolean (0/1, true/false, yes/no, on/off)", key)
		}
	}
	if raw, present := incoming["dist_selfsigned_fallback"]; present && strings.TrimSpace(raw) != "" {
		switch strings.TrimSpace(raw) {
		case "short", "empty", "none":
		default:
			return fmt.Errorf("config %q must be short, empty or none", "dist_selfsigned_fallback")
		}
	}
	if raw, present := incoming["dist_cf_port_variants"]; present && strings.TrimSpace(raw) != "" {
		for _, part := range strings.Split(raw, ",") {
			port, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || port < 1 || port > 65535 {
				return fmt.Errorf("config %q must be a comma-separated list of ports", "dist_cf_port_variants")
			}
		}
	}
	if raw, present := incoming["dist_smart_regions"]; present && strings.TrimSpace(raw) != "" {
		for _, part := range strings.Split(raw, ",") {
			code := strings.TrimSpace(part)
			if len(code) != 2 {
				return fmt.Errorf("config %q must be a comma-separated list of two-letter region codes", "dist_smart_regions")
			}
			for i := 0; i < 2; i++ {
				if c := code[i]; (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
					return fmt.Errorf("config %q must be a comma-separated list of two-letter region codes", "dist_smart_regions")
				}
			}
		}
	}
	return nil
}

// validateUnmeasuredScoreCap ensures the configured ceiling is finite, in [0,1],
// and below the effective S-grade threshold. 0 explicitly disables the cap.
func validateUnmeasuredScoreCap(capRaw, gradeRaw string) error {
	cap, err := strconv.ParseFloat(strings.TrimSpace(capRaw), 64)
	if err != nil || math.IsNaN(cap) || math.IsInf(cap, 0) || cap < 0 || cap > 1 {
		return fmt.Errorf("config %q must be finite and between 0 and 1", "score_unmeasured_max")
	}
	grade, err := strconv.ParseFloat(strings.TrimSpace(gradeRaw), 64)
	if err != nil || math.IsNaN(grade) || math.IsInf(grade, 0) || grade <= 0 || grade > 1 {
		return fmt.Errorf("config %q must be finite and in (0,1]", "grade_s_min")
	}
	if cap >= grade {
		return fmt.Errorf("config %q (%g) must be below grade_s_min (%g)", "score_unmeasured_max", cap, grade)
	}
	return nil
}

// validateScoringValues rejects non-finite or out-of-range scoring parameters.
func validateScoringValues(incoming map[string]string) error {
	for key, raw := range incoming {
		if _, ok := scoringValidationKeys[key]; !ok {
			continue
		}
		value := strings.TrimSpace(raw)
		if key == "score_jitter_aggregate" {
			if value != "median" && value != "mean" {
				return fmt.Errorf("config %q must be median or mean", key)
			}
			continue
		}
		if key == "score_curve" {
			if value != "log" && value != "exp" {
				return fmt.Errorf("config %q must be log or exp", key)
			}
			continue
		}
		if key == "score_history_since" {
			if value != "" {
				if _, err := time.Parse(time.RFC3339, value); err != nil {
					return fmt.Errorf("config %q must be RFC3339 or empty", key)
				}
			}
			continue
		}
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("config %q must be a finite number", key)
		}
		valid := true
		switch key {
		case "score_decay_alpha":
			valid = n > 0 && n <= 1
		case "score_weight_latency", "score_weight_stability":
			valid = n >= 0 && n <= 1
		case "score_speed_anchor_kbps", "score_speed_neutral_kbps", "score_max_latency_ms", "score_max_jitter_ms":
			valid = n > 0
		case "score_speed_mult_min", "score_speed_mult_max":
			valid = n >= 0 && n <= 2
		case "score_speed_unusable_kbps", "score_speed_gate_kbps", "score_jitter_linear_threshold_ms", "grade_jitter_weight", "grade_fail_cost_ms":
			valid = n >= 0
		case "score_speed_gate_penalty":
			valid = n > 0 && n <= 1
		case "score_unmeasured_max", "grade_s_min", "grade_a_min", "grade_b_min", "grade_c_min":
			valid = n >= 0 && n <= 1
		case "score_latency_curve_k":
			valid = n > 0
		}
		if !valid {
			return fmt.Errorf("config %q is outside its allowed range", key)
		}
	}
	return nil
}

// scoringCrossFieldKeys is every key the cross-field rules read. The
// rules span several former "groups" (the unmeasured cap reads
// grade_s_min; speed thresholds interact), so validation always runs
// over the complete effective map (F1-5).
var scoringCrossFieldKeys = []string{
	"score_unmeasured_max",
	"score_speed_unusable_kbps",
	"score_speed_neutral_kbps",
	"score_speed_gate_kbps",
	"score_speed_anchor_kbps",
	"score_speed_mult_min",
	"score_speed_mult_max",
	"score_weight_latency",
	"score_weight_stability",
	"grade_s_min",
	"grade_a_min",
	"grade_b_min",
	"grade_c_min",
}

// Check the cross-field rules against a single locked snapshot. Never
// read a missing peer from a second query that could fail or observe a
// different edit. F1-5: touching ANY cross-field key revalidates the
// whole effective map — the previous per-group gating let an update
// that touched only one group persist (or keep) an invalid combination
// in another group, and the unmeasured-cap early return skipped the
// speed/grade rules entirely.
func validateScoringConfig(previous, incoming map[string]string) error {
	touched := false
	for _, key := range scoringCrossFieldKeys {
		if _, ok := incoming[key]; ok {
			touched = true
			break
		}
	}
	if !touched {
		return nil
	}
	values := make(map[string]string, len(scoringCrossFieldKeys))
	for _, key := range scoringCrossFieldKeys {
		values[key] = effectiveValue(previous, incoming, key)
	}
	if err := validateScoringValues(values); err != nil {
		return err
	}
	return validateScoringCrossFields(values)
}

func touchesGroup(incoming map[string]string, keys []string) bool {
	for _, k := range keys {
		if _, ok := incoming[k]; ok {
			return true
		}
	}
	return false
}

func effectiveValue(previous, incoming map[string]string, key string) string {
	if raw, ok := incoming[key]; ok {
		return strings.TrimSpace(raw)
	}
	if raw, ok := previous[key]; ok {
		return strings.TrimSpace(raw)
	}
	return model.DefaultConfigs[key]
}

func validateScoringCrossFields(values map[string]string) error {
	// The map has already passed validateScoringValues.
	num := func(k string) float64 { n, _ := strconv.ParseFloat(strings.TrimSpace(values[k]), 64); return n }
	// F1-5: the cap check used to return early, skipping every other
	// cross-field rule whenever score_unmeasured_max was in the group.
	// The caller now always passes the complete effective map, so all
	// rules run unconditionally.
	if err := validateUnmeasuredScoreCap(values["score_unmeasured_max"], values["grade_s_min"]); err != nil {
		return err
	}
	// Unmeasured scores use neutral speed; ordered thresholds avoid zeroing
	// them or making the gate/multiplier ceiling unreachable (audit B-M4).
	if num("score_speed_unusable_kbps") > num("score_speed_neutral_kbps") {
		return fmt.Errorf("score_speed_unusable_kbps must be <= score_speed_neutral_kbps")
	}
	if gate := num("score_speed_gate_kbps"); gate > 0 && gate <= num("score_speed_unusable_kbps") {
		return fmt.Errorf("score_speed_gate_kbps must be 0 or > score_speed_unusable_kbps")
	}
	if num("score_speed_anchor_kbps") <= num("score_speed_neutral_kbps") {
		return fmt.Errorf("score_speed_anchor_kbps must be > score_speed_neutral_kbps")
	}
	if num("score_speed_mult_min") > num("score_speed_mult_max") {
		return fmt.Errorf("score_speed_mult_min must be <= score_speed_mult_max")
	}
	if num("score_weight_latency")+num("score_weight_stability") <= 0 {
		return fmt.Errorf("score latency/stability weights cannot both be zero")
	}
	if !(num("grade_s_min") > num("grade_a_min") && num("grade_a_min") > num("grade_b_min") && num("grade_b_min") > num("grade_c_min")) {
		return fmt.Errorf("grade thresholds must descend S>A>B>C")
	}
	return nil
}

func validateWindowConstraints(previous, incoming map[string]string) error {
	// Each group's first key is a history-retention window; the rest are
	// consumers that read that history. The check-run group covers every
	// archive/evaluation window plus the fixed 7-day time-health
	// aggregation, mirroring the derived retention in cleanup (B10#1).
	groups := [][]string{
		{"fetch_history_window_days", "fetch_dead_window_days"},
		{"check_run_history_days", "node_dead_window_days", "node_dead_retention_days", "node_never_alive_retention_days", "node_exhausted_archive_hours"},
	}
	for _, group := range groups {
		if !touchesGroup(incoming, group) {
			continue
		}
		windows := make(map[string]int, len(group))
		for _, key := range group {
			value, err := strconv.Atoi(effectiveValue(previous, incoming, key))
			if err != nil || !settings.ValidLimit(key, value) {
				return fmt.Errorf("invalid window %q", key)
			}
			windows[key] = value
		}
		hist := windows[group[0]]
		if hist == 0 {
			continue // zero disables pruning for this history
		}
		for _, key := range group[1:] {
			days := windows[key]
			if key == "node_exhausted_archive_hours" {
				days = (days + 23) / 24
			}
			if hist < days {
				return fmt.Errorf("%s must cover %s", group[0], key)
			}
		}
		if group[0] == "check_run_history_days" && hist < 7 {
			return fmt.Errorf("check_run_history_days must cover the 7-day time health statistics")
		}
	}
	return nil
}

// scoreConfigRefresher invalidates scoring parameters and refreshes stored scores.
type scoreConfigRefresher interface {
	RefreshAfterConfigChange(context.Context, map[string]struct{}) (int, error)
}

// cacheConfigRefresher schedules a debounced cache rebuild.
type cacheConfigRefresher interface {
	TriggerRebuild(context.Context)
}

// The refresh trigger lives in scoring so its predicate stays the single
// source of truth; this map only bounds float and enum range validation.
var scoringValidationKeys = map[string]struct{}{
	"score_decay_alpha":                {},
	"score_weight_latency":             {},
	"score_weight_stability":           {},
	"score_speed_anchor_kbps":          {},
	"score_speed_neutral_kbps":         {},
	"score_speed_mult_min":             {},
	"score_speed_mult_max":             {},
	"score_speed_unusable_kbps":        {},
	"score_speed_gate_kbps":            {},
	"score_speed_gate_penalty":         {},
	"score_unmeasured_max":             {},
	"score_latency_curve_k":            {},
	"score_jitter_linear_threshold_ms": {},
	"score_max_latency_ms":             {},
	"score_max_jitter_ms":              {},
	"score_jitter_aggregate":           {},
	"score_history_since":              {},
	"score_curve":                      {},
	"grade_jitter_weight":              {},
	"grade_fail_cost_ms":               {},
	"grade_s_min":                      {},
	"grade_a_min":                      {},
	"grade_b_min":                      {},
	"grade_c_min":                      {},
}

var cacheRefreshKeys = map[string]struct{}{
	"node_max_stale_hours":            {},
	"node_distribute_filter":          {},
	"node_distribute_filter_hard_ban": {},
	"default_sponsor_text":            {},
}

// validateDistributeFilter rejects a node_distribute_filter expression
// that does not compile against the node env, so a syntax error cannot
// be stored and silently disable filtering at rebuild time (audit 5-5).
func validateDistributeFilter(incoming map[string]string) error {
	expr, ok := incoming["node_distribute_filter"]
	if !ok {
		return nil
	}
	// A whitespace-only filter means "clear the filter": normalise it
	// to "" so the stored value can never freeze cache rebuilds
	// (audit A13).
	if strings.TrimSpace(expr) == "" {
		incoming["node_distribute_filter"] = ""
		return nil
	}
	if err := filter.ValidateBool(expr, filter.NodeFilterEnv{}); err != nil {
		return fmt.Errorf("node_distribute_filter: %w", err)
	}
	return nil
}

// validateNodeNameTemplate keeps invalid names from reaching clients that reject
// the whole subscription on an empty or malformed proxy name (C-L4 / D-03).
func validateNodeNameTemplate(incoming map[string]string) error {
	tpl, ok := incoming["node_name_template"]
	if !ok || strings.TrimSpace(tpl) == "" {
		return nil
	}
	if err := naming.ValidateTemplate(tpl); err != nil {
		return fmt.Errorf("node_name_template: %w", err)
	}
	return nil
}

func changedConfigKeys(previous, incoming map[string]string) map[string]struct{} {
	changed := make(map[string]struct{})
	for key, value := range incoming {
		if old, ok := previous[key]; !ok || old != value {
			changed[key] = struct{}{}
		}
	}
	return changed
}

func hasConfigKey(keys map[string]struct{}, candidates map[string]struct{}) bool {
	for key := range keys {
		if _, ok := candidates[key]; ok {
			return true
		}
	}
	return false
}

func refreshRuntimeConfig(ctx context.Context, changed map[string]struct{}, scorer scoreConfigRefresher, cache cacheConfigRefresher) {
	hasScoring := scoring.AffectsStoredScores(changed)
	hasCache := hasConfigKey(changed, cacheRefreshKeys)
	if hasScoring && scorer != nil {
		safe.Go("config-scoring-refresh", func() {
			refreshCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			n, err := scorer.RefreshAfterConfigChange(refreshCtx, changed)
			if err != nil {
				log.Error().Err(err).Int("updated", n).Msg("config: scoring refresh failed")
				// The cache keys in the same batch are independent of the
				// scoring outcome: their rebuild must not be skipped just
				// because the rescore failed (audit 6-14).
				if hasCache && cache != nil {
					cache.TriggerRebuild(ctx)
				}
				return
			}
			log.Info().Int("updated", n).Msg("config: scoring refresh complete")
			if cache != nil {
				cache.TriggerRebuild(ctx)
			}
		})
		return
	}
	if (hasCache || hasScoring) && cache != nil {
		cache.TriggerRebuild(ctx)
	}
}

// ConfigHandler implements GET/PUT /api/v1/config.
type ConfigHandler struct {
	db     *gorm.DB
	scorer scoreConfigRefresher
	cache  cacheConfigRefresher
	// updateMu serializes config writers in-process (R23 A-1): SQLite has
	// no advisory lock and GORM's SQLite dialect emits no FOR UPDATE, so
	// with multiple connections two concurrent PUTs could both pass the
	// If-Match/ETag check and the later writer would hit "database is
	// locked" or silently overwrite. On PostgreSQL the advisory lock
	// already serializes; this mutex is harmless redundancy there.
	updateMu sync.Mutex
}

var errConfigConflict = errors.New("config changed since the client read it")

// isMachineConfigKey reports whether a configs row is machine-owned state
// (queues, quota snapshots) rather than an operator-editable setting. The
// config page must not restore these from a stale form, and the ETag must not
// move when they change (P1-A: 人工字段 only; machine state is exposed via
// the normal GET map).
func isMachineConfigKey(k string) bool {
	// subscribe_token is machine-owned for this endpoint's purposes: it is
	// rotated through the TokenManager, which publishes to its cache on
	// write. A generic PUT here updated the row behind the manager's back
	// and the old token kept working until the cache aged out (audit 6-11).
	// extaccess_public_host is likewise owned by the extaccess endpoint
	// (its doc says to modify it there): a generic PUT restoring a stale
	// dashboard copy would silently revert the public host (reaudit RA-9).
	for _, key := range machineConfigExactKeys {
		if k == key {
			return true
		}
	}
	for _, prefix := range machineConfigKeyPrefixes {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func configETag(rows []model.Config) string {
	// F1-20: only declared operator keys describe the editable state.
	// Machine rows churn constantly (P1-A), and undeclared persisted
	// rows are preserved by Update but remain excluded — neither may
	// move the ETag.
	declared := declaredConfigKeys()
	copyRows := make([]model.Config, 0, len(rows))
	for _, row := range rows {
		if isMachineConfigKey(row.Key) || !declared[row.Key] {
			continue
		}
		copyRows = append(copyRows, row)
	}
	sort.Slice(copyRows, func(i, j int) bool { return copyRows[i].Key < copyRows[j].Key })
	h := sha256.New()
	for _, row := range copyRows {
		h.Write([]byte(row.Key))
		h.Write([]byte{0})
		h.Write([]byte(row.Value))
		h.Write([]byte{0})
	}
	return `"` + hex.EncodeToString(h.Sum(nil)) + `"`
}

// Get handles GET /api/v1/config — returns the full KV config map.
func (h *ConfigHandler) Get(c *gin.Context) {
	// The map can carry subscribe_token; never store it (reaudit5 L2).
	c.Header("Cache-Control", "private, no-store")
	var rows []model.Config
	if err := h.db.Find(&rows).Error; err != nil {
		response.InternalError(c, "failed to get configs")
		return
	}
	cm := make(api.ConfigMap, len(rows))
	for _, r := range rows {
		cm[r.Key] = r.Value
	}
	c.Header("ETag", configETag(rows))
	c.Header("X-Paily-Machine-Keys", machineConfigKeysHeader())
	c.JSON(http.StatusOK, cm)
}

// Docs handles GET /api/v1/config/docs — returns each key's explanation.
//
// It is a separate endpoint because GET /api/v1/config is a flat
// map[string]string that the UI binds straight into form fields; widening the
// value type would break that binding for every key. Keeping the notes beside
// the values lets the config page show why a number is what it is without
// changing the shape operators already edit.
func (h *ConfigHandler) Docs(c *gin.Context) {
	var rows []model.Config
	if err := h.db.Select("key", "description").Find(&rows).Error; err != nil {
		response.InternalError(c, "failed to get config docs")
		return
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		if r.Description != "" {
			out[r.Key] = r.Description
		}
	}
	c.JSON(http.StatusOK, out)
}

// Update handles PUT /api/v1/config — upserts each key/value pair and returns
// the full updated config map.
func (h *ConfigHandler) Update(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	var req api.ConfigUpdateJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}
	if req == nil {
		response.BadRequest(c, "config must be an object")
		return
	}
	var previous map[string]string
	var changed map[string]struct{}
	var rows []model.Config
	var ignored, unrecognized []string
	// Validate and write inside one transaction: a half-applied batch would
	// leave the cleanup window shorter than the dead-evaluation window, and the
	// cleanup goroutine would then delete records the dead logic still needs.
	var validationErr error
	h.updateMu.Lock()
	locked := true
	defer func() {
		if locked {
			h.updateMu.Unlock()
		}
	}()
	now := time.Now()
	txErr := h.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		// FOR UPDATE cannot lock a row that does not exist yet (a brand-new
		// key), so two concurrent first-writes both saw an empty beforeRows and
		// the If-Match check passed both. Serialize config writers first
		// (P1-A; same advisory-lock pattern as checkqueue.lock). This is
		// also the lock cfquota.PublishExhausted takes before its own
		// publish lock, so the PUT's key-order row locks below can never
		// deadlock against publish's write order (reaudit3 storage low-3).
		if err := cfquota.ConfigWriteLock(tx); err != nil {
			return err
		}
		var beforeRows []model.Config
		// F1-18 sweep: lock rows in key order so concurrent config
		// transactions take row locks deterministically.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Order("key").Find(&beforeRows).Error; err != nil {
			return err
		}
		if expected := c.GetHeader("If-Match"); expected != "" && expected != configETag(beforeRows) {
			return errConfigConflict
		}
		// F1-20: Keep undeclared rows in the database so a rollback or a future
		// subsystem does not lose its settings. They remain outside `previous`
		// and configETag, so they are not merged into effective config or its ETag.
		declared := declaredConfigKeys()
		previous = make(map[string]string, len(beforeRows))
		var undeclaredKeys []string
		for _, row := range beforeRows {
			if isMachineConfigKey(row.Key) || declared[row.Key] {
				previous[row.Key] = row.Value
				continue
			}
			undeclaredKeys = append(undeclaredKeys, row.Key)
		}
		// Astra-19 / A-15: old clients may send machine state or typos. Only
		// accepted settings participate in validation, writes and refreshes.
		req, ignored, unrecognized = partitionConfigKeys(req)
		if len(undeclaredKeys) > 0 {
			log.Warn().Strs("keys", undeclaredKeys).Msg("config update: ignored undeclared persisted keys")
		}
		if err := validateNumericConfigs(req); err != nil {
			validationErr = err
			return err
		}
		if err := validateDistConfigs(req); err != nil {
			validationErr = err
			return err
		}
		if err := validateScoringValues(req); err != nil {
			validationErr = err
			return err
		}
		if err := validateScoringConfig(previous, req); err != nil {
			validationErr = err
			return err
		}
		if err := validateWindowConstraints(previous, req); err != nil {
			validationErr = err
			return err
		}
		if err := validateDistributeFilter(req); err != nil {
			validationErr = err
			return err
		}
		if err := validateNodeNameTemplate(req); err != nil {
			validationErr = err
			return err
		}
		changed = changedConfigKeys(previous, req)
		for k := range changed {
			row := model.Config{Key: k, Value: req[k], UpdatedAt: now, Description: model.ConfigDocs[k]}
			if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}},
				DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"})}).Create(&row).Error; err != nil {
				return err
			}
		}
		if len(changed) == 0 {
			rows = beforeRows
			return nil
		}
		// The response and ETag must describe this commit, not a later edit.
		return tx.Find(&rows).Error
	})
	if txErr != nil {
		if errors.Is(txErr, errConfigConflict) {
			c.JSON(http.StatusConflict, gin.H{"error": "config changed; reload before saving"})
			return
		}
		if validationErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": validationErr.Error()})
			return
		}
		response.InternalError(c, "failed to update config")
		return
	}
	h.updateMu.Unlock()
	locked = false
	refreshRuntimeConfig(context.Background(), changed, h.scorer, h.cache)
	cm := make(api.ConfigMap, len(rows))
	for _, r := range rows {
		cm[r.Key] = r.Value
	}
	c.Header("ETag", configETag(rows))
	c.Header("X-Paily-Machine-Keys", machineConfigKeysHeader())
	if value := configKeyListHeader(ignored); value != "" {
		c.Header("X-Paily-Ignored-Keys", value)
	}
	if value := configKeyListHeader(unrecognized); value != "" {
		c.Header("X-Paily-Unrecognized-Keys", value)
	}
	c.JSON(http.StatusOK, cm)
}
