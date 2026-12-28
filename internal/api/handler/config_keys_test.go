package handler

import (
	"reflect"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

func TestPartitionConfigKeys(t *testing.T) {
	defaults, docs := model.DefaultConfigs, model.ConfigDocs
	numeric := numericConfigRules
	scoring, cache := scoringValidationKeys, cacheRefreshKeys
	t.Cleanup(func() {
		model.DefaultConfigs, model.ConfigDocs = defaults, docs
		numericConfigRules = numeric
		scoringValidationKeys, cacheRefreshKeys = scoring, cache
	})
	// Isolate the registries so overlap cannot hide a missing recognition path.
	model.DefaultConfigs = map[string]string{"known_default": ""}
	model.ConfigDocs = map[string]string{"known_doc": ""}
	rule := numericConfigRules[0]
	rule.key = "known_numeric"
	numericConfigRules = append(numericConfigRules[:0:0], rule)
	scoringValidationKeys = map[string]struct{}{"known_scoring": {}}
	cacheRefreshKeys = map[string]struct{}{"known_cache": {}}

	wantAccepted := map[string]string{
		"known_default":   "1",
		"known_doc":       "2",
		"known_numeric":   "3",
		"known_scoring":   "4",
		"known_cache":     "5",
		"ech_checker_tag": "7",
	}
	req := make(map[string]string)
	for key, value := range wantAccepted {
		req[key] = value
	}
	for _, key := range []string{"cf_module", "cf_usage_account", "cf_retest_claim_account", "dist_max_nods", "existing_key", "false_existing"} {
		req[key] = "stale"
	}
	before := make(map[string]string)
	for key, value := range req {
		before[key] = value
	}
	// F1-20: a persisted row no longer legitimizes its key — existing_key
	// is unrecognized even though a database row for it may exist.
	accepted, ignored, unrecognized := partitionConfigKeys(req)
	if !reflect.DeepEqual(accepted, wantAccepted) {
		t.Fatalf("accepted: got %v want %v", accepted, wantAccepted)
	}
	if want := []string{"cf_module", "cf_retest_claim_account", "cf_usage_account"}; !reflect.DeepEqual(ignored, want) {
		t.Fatalf("ignored: got %v want %v", ignored, want)
	}
	if want := []string{"dist_max_nods", "existing_key", "false_existing"}; !reflect.DeepEqual(unrecognized, want) {
		t.Fatalf("unrecognized: got %v want %v", unrecognized, want)
	}
	if !reflect.DeepEqual(req, before) {
		t.Fatal("partition mutated its request")
	}
}

func TestMachineConfigKeysHeader(t *testing.T) {
	const want = "check_urgent_ids,cf_exhausted_ids,cf_exhausted_day,cf_retest_ids,cf_retest_generations,cf_retest_queued_at,cf_exhausted_state,cf_module,subscribe_token,extaccess_public_host,cf_usage_*,cf_retest_claim_*"
	if got := machineConfigKeysHeader(); got != want {
		t.Fatalf("machine keys header: got %q want %q", got, want)
	}
	// Building a header must not append wildcards into the ownership data.
	if got := machineConfigKeysHeader(); got != want {
		t.Fatalf("second machine keys header: got %q want %q", got, want)
	}
}

func TestConfigKeyListHeader(t *testing.T) {
	keys := []string{"valid-key_1", "bad,key", "bad\r\nHeader", "bad*key", "bad key", "非ASCII", ""}
	if got := configKeyListHeader(keys); got != "valid-key_1" {
		t.Fatalf("unsafe response header: %q", got)
	}
	if got := configKeyListHeader(nil); got != "" {
		t.Fatalf("empty key list: %q", got)
	}
}

// Astra-19: publishing ownership must not change PUT filtering or P1-A ETags.
func TestIsMachineConfigKeyRegression(t *testing.T) {
	keys := []string{
		"check_urgent_ids",
		"cf_exhausted_ids",
		"cf_exhausted_day",
		"cf_retest_ids",
		"cf_module",
		"subscribe_token",
		"extaccess_public_host",
		"cf_usage_",
		"cf_usage_account",
		"cf_retest_claim_",
		"cf_retest_claim_account",
	}
	for _, key := range keys {
		if !isMachineConfigKey(key) {
			t.Errorf("%q is no longer machine-owned", key)
		}
		a := []model.Config{{Key: "dist_max_nodes", Value: "40"}, {Key: key, Value: "old"}}
		b := []model.Config{{Key: "dist_max_nodes", Value: "40"}, {Key: key, Value: "new"}}
		if configETag(a) != configETag(b) {
			t.Errorf("%q moved the operator ETag", key)
		}
	}
	for _, key := range []string{"", "cf_module_extra", "cf_usage", "cf_retest_claim", "prefix_cf_usage_account", "dist_max_nodes"} {
		if isMachineConfigKey(key) {
			t.Errorf("%q incorrectly classified as machine-owned", key)
		}
	}
}

// F1-20: an undeclared persisted row must not move the operator ETag —
// Update discards such rows, so they are not part of the editable state.
func TestConfigETagIgnoresUndeclaredKeys(t *testing.T) {
	base := []model.Config{{Key: "dist_max_nodes", Value: "40"}}
	withUndeclared := []model.Config{
		{Key: "dist_max_nodes", Value: "40"},
		{Key: "legacy_typo_key", Value: "stale"},
	}
	if configETag(base) != configETag(withUndeclared) {
		t.Fatal("undeclared persisted key moved the operator ETag")
	}
	changed := []model.Config{{Key: "dist_max_nodes", Value: "41"}}
	if configETag(base) == configETag(changed) {
		t.Fatal("a declared-key change did not move the ETag")
	}
}
