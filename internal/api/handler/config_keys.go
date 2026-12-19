package handler

import (
	"regexp"
	"sort"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/rs/zerolog/log"
)

// Astra-19: publishing the ownership rules keeps generic editors aligned with PUT.
var machineConfigExactKeys = []string{
	"check_urgent_ids",
	"cf_exhausted_ids",
	"cf_exhausted_day",
	"cf_retest_ids",
	"cf_module",
	"subscribe_token",
	"extaccess_public_host",
}

var machineConfigKeyPrefixes = []string{"cf_usage_", "cf_retest_claim_"}

func machineConfigKeysHeader() string {
	entries := append([]string(nil), machineConfigExactKeys...)
	for _, prefix := range machineConfigKeyPrefixes {
		entries = append(entries, prefix+"*")
	}
	return strings.Join(entries, ",")
}

// A-15: reject dead typo rows without breaking existing, unseeded settings.
// Machine ownership takes precedence even when a key is documented or persisted.
func partitionConfigKeys(req map[string]string, existing map[string]bool) (accepted map[string]string, ignored, unrecognized []string) {
	recognized := map[string]bool{"ech_checker_tag": true}
	for key := range model.DefaultConfigs {
		recognized[key] = true
	}
	for key := range model.ConfigDocs {
		recognized[key] = true
	}
	for key := range scoringValidationKeys {
		recognized[key] = true
	}
	for key := range cacheRefreshKeys {
		recognized[key] = true
	}
	for _, rule := range numericConfigRules {
		recognized[rule.key] = true
	}
	for key, exists := range existing {
		recognized[key] = recognized[key] || exists
	}
	accepted = make(map[string]string)
	for key, value := range req {
		switch {
		case isMachineConfigKey(key):
			ignored = append(ignored, key)
		case recognized[key]:
			accepted[key] = value
		default:
			unrecognized = append(unrecognized, key)
		}
	}
	sort.Strings(ignored)
	sort.Strings(unrecognized)
	return accepted, ignored, unrecognized
}

var configHeaderKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Astra-19 / A-15: request-controlled names must not inject headers or ambiguous
// comma-separated entries. The log preserves evidence of names we cannot echo.
func configKeyListHeader(keys []string) string {
	safeKeys := make([]string, 0, len(keys))
	for _, key := range keys {
		if !configHeaderKeyPattern.MatchString(key) {
			log.Warn().Str("key", key).Msg("config update: key omitted from response header")
			continue
		}
		safeKeys = append(safeKeys, key)
	}
	return strings.Join(safeKeys, ",")
}
