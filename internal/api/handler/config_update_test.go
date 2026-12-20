package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
)

func TestEffectiveSettingsRespectPartialUpdates(t *testing.T) {
	if err := validateScoringValues(model.DefaultConfigs); err != nil {
		t.Fatalf("dashboard could not save seeded config: %v", err)
	}
	for _, mode := range []string{"mean", "median", "fastest", "1"} {
		err := validateScoringValues(map[string]string{"score_jitter_aggregate": mode})
		if (err == nil) != (mode == "mean" || mode == "median") {
			t.Errorf("%s: %v", mode, err)
		}
	}
	for _, change := range []map[string]string{{"grade_b_min": "0.85"}, {"score_speed_mult_min": "1.9"}, {"score_weight_stability": "0"}, {"score_unmeasured_max": "0.87"}} {
		if err := validateScoringConfig(map[string]string{"score_weight_latency": "0"}, change); err == nil {
			t.Errorf("invalid partial edit accepted: %v", change)
		}
	}
	for _, v := range []string{"0", " 7 ", "1"} {
		if err := validateWindowConstraints(nil, map[string]string{"fetch_history_window_days": v}); (err != nil) != (v == "1") {
			t.Errorf("history %s: %v", v, err)
		}
	}
	for _, change := range []map[string]string{{"node_alive_check_window_minutes": "-1"}, {"check_unverified_min_score_pct": "101"}, {"node_dead_window_days": "106752"}, {"node_exhausted_archive_hours": "2562048"}} {
		if err := validateNumericConfigs(change); err == nil {
			t.Errorf("invalid limit accepted: %v", change)
		}
	}
}

func TestConfigUpdateKeepsSystemQueueAndDescription(t *testing.T) {
	const body = `{"check_urgent_ids":"stale","dist_max_nodes":"40"}`
	db := dbtest.Open(t, dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "pg_advisory_xact_lock", Write: true},
		dbtest.Step{SQL: "FOR UPDATE", Columns: "key value", Rows: []dbtest.Row{{"check_urgent_ids", "new"}, {"dist_max_nodes", "10"}}},
		dbtest.Step{SQL: "ON CONFLICT", Write: true, Check: func(query string) {
			_, update, ok := strings.Cut(query, "DO UPDATE SET")
			if !ok || strings.Contains(update, "description") {
				t.Error("saving a value must not erase its help")
			}
		}},
		dbtest.Step{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{{"check_urgent_ids", "new"}, {"dist_max_nodes", "40"}}}, dbtest.Step{SQL: "COMMIT", Write: true})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/config", strings.NewReader(body))
	(&ConfigHandler{db: db}).Update(c)
	var values map[string]string
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &values) != nil || values["check_urgent_ids"] != "new" || values["dist_max_nodes"] != "40" || w.Header().Get("ETag") == "" {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-Paily-Machine-Keys"); got != machineConfigKeysHeader() {
		t.Fatalf("machine keys header: %q", got)
	}
	if got := w.Header().Get("X-Paily-Ignored-Keys"); got != "check_urgent_ids" {
		t.Fatalf("ignored keys header: %q", got)
	}
	if got := w.Header().Get("X-Paily-Unrecognized-Keys"); got != "" {
		t.Fatalf("unexpected unrecognized keys header: %q", got)
	}
}

// P1-A: the ETag describes the operator-editable settings only — machine
// state changing (cf_usage_*, queues) must not move it and cause a false
// conflict on the next save.
func TestConfigETagIgnoresMachineKeys(t *testing.T) {
	a := []model.Config{{Key: "dist_max_nodes", Value: "40"}, {Key: "cf_usage_abc", Value: `{"total_today":1}`}}
	b := []model.Config{{Key: "dist_max_nodes", Value: "40"}, {Key: "cf_usage_abc", Value: `{"total_today":2}`}}
	if configETag(a) != configETag(b) {
		t.Fatal("machine-state change moved the ETag")
	}
	c := []model.Config{{Key: "dist_max_nodes", Value: "41"}, {Key: "cf_usage_abc", Value: `{"total_today":1}`}}
	if configETag(a) == configETag(c) {
		t.Fatal("an operator-editable change did not move the ETag")
	}
}

func TestScoringOnlyRefreshPublishesCache(t *testing.T) {
	events := make(chan string, 2)
	refreshRuntimeConfig(context.Background(), map[string]struct{}{"score_jitter_aggregate": {}}, fakeScoreRefresh{events: events}, fakeCacheRefresh{events: events})
	for _, want := range []string{"score", "cache"} {
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("got %s want %s", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing %s", want)
		}
	}
}

func TestSpeedRefreshHoursTriggersScoringAndCacheRefresh(t *testing.T) {
	events := make(chan string, 2)
	refreshRuntimeConfig(
		context.Background(),
		map[string]struct{}{"check_speed_refresh_hours": {}},
		fakeScoreRefresh{events: events},
		fakeCacheRefresh{events: events},
	)
	for _, want := range []string{"score", "cache"} {
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("got %s want %s", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing %s", want)
		}
	}
}

func TestUnrelatedConfigDoesNotTriggerRefresh(t *testing.T) {
	events := make(chan string, 2)
	refreshRuntimeConfig(
		context.Background(),
		map[string]struct{}{"some_unrelated_key": {}},
		fakeScoreRefresh{events: events},
		fakeCacheRefresh{events: events},
	)
	select {
	case got := <-events:
		t.Fatalf("unexpected refresh event %q", got)
	case <-time.After(20 * time.Millisecond):
	}
}

// F1-20: an undeclared persisted row is deleted inside the update
// transaction (and the locking read takes rows in key order, F1-18),
// instead of legitimizing its key for this and every later save.
func TestConfigUpdateDiscardsUndeclaredDBRows(t *testing.T) {
	const body = `{"dist_max_nodes":"40"}`
	db := dbtest.Open(t, dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "pg_advisory_xact_lock", Write: true},
		dbtest.Step{SQL: "FOR UPDATE", Columns: "key value", Rows: []dbtest.Row{{"dist_max_nodes", "40"}, {"legacy_typo_key", "stale"}}, Check: func(query string) {
			if !strings.Contains(query, "ORDER BY") {
				t.Errorf("locking read lacks deterministic key order: %s", query)
			}
		}},
		dbtest.Step{SQL: `DELETE FROM "configs"`, Write: true, Args: dbtest.Row{"legacy_typo_key"}},
		dbtest.Step{SQL: "COMMIT", Write: true})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/config", strings.NewReader(body))
	(&ConfigHandler{db: db}).Update(c)
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
}
