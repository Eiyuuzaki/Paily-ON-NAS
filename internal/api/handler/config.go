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
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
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
	{"cf_per_worker_max", false},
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
		if n < 0 {
			return fmt.Errorf("config %q must not be negative: a negative window moves the cleanup cutoff into the future and would delete every row", rule.key)
		}
		if !rule.allowZero && n == 0 {
			return fmt.Errorf("config %q must be greater than zero", rule.key)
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
		if _, ok := scoringRefreshKeys[key]; !ok {
			continue
		}
		value := strings.TrimSpace(raw)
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
	if err := validateScoringCrossFields(incoming); err != nil {
		return err
	}
	return nil
}

func validateScoringCrossFields(incoming map[string]string) error {
	read := func(key string) (float64, bool) {
		raw, ok := incoming[key]
		if !ok {
			return 0, false
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
	}
	if lo, okLo := read("score_speed_mult_min"); okLo {
		if hi, okHi := read("score_speed_mult_max"); okHi && lo > hi {
			return fmt.Errorf("score_speed_mult_min must be <= score_speed_mult_max")
		}
	}
	gradeKeys := []string{"grade_s_min", "grade_a_min", "grade_b_min", "grade_c_min"}
	grades := make([]float64, len(gradeKeys))
	allGrades := true
	for i, key := range gradeKeys {
		grades[i], allGrades = func() (float64, bool) { v, ok := read(key); return v, ok && allGrades }()
	}
	if allGrades {
		for i := 0; i+1 < len(grades); i++ {
			if grades[i] <= grades[i+1] {
				return fmt.Errorf("grade thresholds must descend S>A>B>C")
			}
		}
	}
	if l, lok := read("score_weight_latency"); lok {
		if s, sok := read("score_weight_stability"); sok && l+s <= 0 {
			return fmt.Errorf("score latency/stability weights cannot both be zero")
		}
	}
	return nil
}

// validateScoringConfig checks the effective cap and grade threshold when either
// setting changes, keeping separate PUT requests from creating an invalid pair.
func validateScoringConfig(db *gorm.DB, incoming map[string]string) error {
	_, capChanged := incoming["score_unmeasured_max"]
	_, gradeChanged := incoming["grade_s_min"]
	if !capChanged && !gradeChanged {
		return nil
	}
	read := func(key string, fallback string) (string, error) {
		if value, ok := incoming[key]; ok {
			return value, nil
		}
		var row model.Config
		err := db.Where("key = ?", key).First(&row).Error
		if err != nil {
			return fallback, nil
		}
		return row.Value, nil
	}
	capRaw, err := read("score_unmeasured_max", model.DefaultConfigs["score_unmeasured_max"])
	if err != nil {
		return err
	}
	gradeRaw, err := read("grade_s_min", model.DefaultConfigs["grade_s_min"])
	if err != nil {
		return err
	}
	return validateUnmeasuredScoreCap(capRaw, gradeRaw)
}

// windowConstraints lists pairs where the history (cleanup) window must be >=
// the dead-evaluation window so the cleanup goroutine never deletes records
// that the dead-evaluation logic still needs.
var windowConstraints = [][2]string{
	{"fetch_history_window_days", "fetch_dead_window_days"},
	{"check_run_history_days", "node_dead_window_days"},
}

// validateWindowConstraints checks that all history windows are >= their paired
// dead-eval windows given the effective merged config (current DB values
// overridden by the incoming update request).
func validateWindowConstraints(db *gorm.DB, incoming map[string]string) error {
	// Build effective values: start with DB values, override with incoming.
	effective := make(map[string]int)
	for _, pair := range windowConstraints {
		for _, key := range pair {
			if _, ok := effective[key]; ok {
				continue
			}
			if v, inReq := incoming[key]; inReq {
				n, err := strconv.Atoi(v)
				// 0 is the documented way to disable these rules: all four window keys
				// are marked allowZero in numericConfigRules. Rejecting 0 here made that
				// impossible through PUT /api/v1/config, which is the only entry point -
				// validateNumericConfigs accepted the value and this check then refused
				// it, so the two validators disagreed about the same key.
				if err != nil || n < 0 {
					return fmt.Errorf("config %q must not be negative", key)
				}
				effective[key] = n
			} else {
				var cfg model.Config
				if err := db.Where("key = ?", key).First(&cfg).Error; err == nil {
					if n, err2 := strconv.Atoi(cfg.Value); err2 == nil {
						effective[key] = n
					}
				}
			}
		}
	}

	for _, pair := range windowConstraints {
		histKey, deadKey := pair[0], pair[1]
		histVal, histOK := effective[histKey]
		deadVal, deadOK := effective[deadKey]
		if histOK && deadOK && histVal < deadVal {
			return fmt.Errorf(
				"%s (%d) must be >= %s (%d): "+
					"the cleanup window must cover the dead-evaluation window",
				histKey, histVal, deadKey, deadVal,
			)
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

var scoringRefreshKeys = map[string]struct{}{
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
	"node_max_stale_hours":   {},
	"node_distribute_filter": {},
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
	hasScoring := hasConfigKey(changed, scoringRefreshKeys)
	hasCache := hasConfigKey(changed, cacheRefreshKeys)
	if hasScoring && scorer != nil {
		safe.Go("config-scoring-refresh", func() {
			refreshCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			n, err := scorer.RefreshAfterConfigChange(refreshCtx, changed)
			if err != nil {
				log.Error().Err(err).Int("updated", n).Msg("config: scoring refresh failed")
				return
			}
			log.Info().Int("updated", n).Msg("config: scoring refresh complete")
			if hasCache && cache != nil {
				cache.TriggerRebuild(ctx)
			}
		})
		return
	}
	if hasCache && cache != nil {
		cache.TriggerRebuild(ctx)
	}
}

// ConfigHandler implements GET/PUT /api/v1/config.
type ConfigHandler struct {
	db     *gorm.DB
	scorer scoreConfigRefresher
	cache  cacheConfigRefresher
}

var errConfigConflict = errors.New("config changed since the client read it")

func configETag(rows []model.Config) string {
	copyRows := append([]model.Config(nil), rows...)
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
	var req api.ConfigUpdateJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}
	previous := make(map[string]string, len(req))
	// Validate and write inside one transaction: a half-applied batch would
	// leave the cleanup window shorter than the dead-evaluation window, and the
	// cleanup goroutine would then delete records the dead logic still needs.
	var validationErr error
	now := time.Now()
	txErr := h.db.WithContext(c).Transaction(func(tx *gorm.DB) error {
		var beforeRows []model.Config
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Find(&beforeRows).Error; err != nil {
			return err
		}
		if expected := c.GetHeader("If-Match"); expected != "" && expected != configETag(beforeRows) {
			return errConfigConflict
		}
		for key := range req {
			var row model.Config
			err := tx.Select("value").Where("key = ?", key).First(&row).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read existing config %q: %w", key, err)
			}
			previous[key] = row.Value
		}
		if err := validateNumericConfigs(req); err != nil {
			validationErr = err
			return err
		}
		if err := validateScoringValues(req); err != nil {
			validationErr = err
			return err
		}
		if err := validateScoringConfig(tx, req); err != nil {
			validationErr = err
			return err
		}
		if err := validateWindowConstraints(tx, req); err != nil {
			validationErr = err
			return err
		}
		for k, v := range req {
			row := model.Config{Key: k, Value: v, UpdatedAt: now}
			if err := tx.Save(&row).Error; err != nil {
				return err
			}
		}
		return nil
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
	changed := changedConfigKeys(previous, req)
	refreshRuntimeConfig(context.Background(), changed, h.scorer, h.cache)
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
	c.JSON(http.StatusOK, cm)
}
