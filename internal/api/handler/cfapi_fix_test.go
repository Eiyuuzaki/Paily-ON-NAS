package handler

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format"
)

// Audit 6-11 / reaudit RA-9: keys owned by dedicated endpoints must stay out
// of the generic config PUT (and therefore out of its ETag).
func TestMachineConfigKeysCoverDedicatedEndpoints(t *testing.T) {
	for _, k := range []string{"subscribe_token", "cf_exhausted_day", "extaccess_public_host", "cf_usage_x"} {
		if !isMachineConfigKey(k) {
			t.Fatalf("%s must be machine-owned", k)
		}
	}
	if isMachineConfigKey("dist_max_nodes") {
		t.Fatal("ordinary editable key must not be machine-owned")
	}
}

// Audit 6-7: a cache entry's usage day comes from usage_date when present,
// else from the fetch timestamp's UTC date (legacy entries).
func TestUsageEntryDate(t *testing.T) {
	fetched := time.Date(2026, 12, 19, 23, 59, 0, 0, time.UTC)
	if got := usageEntryDate("2026-12-19", fetched); got != "2026-12-19" {
		t.Fatalf("explicit usage_date = %q", got)
	}
	if got := usageEntryDate("", fetched); got != "2026-12-19" {
		t.Fatalf("legacy fallback = %q", got)
	}
	// A non-UTC fetch stamp still resolves to its UTC calendar day.
	local := time.Date(2026, 12, 20, 1, 30, 0, 0, time.FixedZone("CST", 8*3600))
	if got := usageEntryDate("", local); got != "2026-12-19" {
		t.Fatalf("UTC conversion = %q", got)
	}
}

// Verify V-FormatConfig: saving a format config trial-generates first, so a
// config that breaks generation is rejected at save time.
func TestTrialGenerateRejectsBrokenConfig(t *testing.T) {
	factory, ok := format.Get("clash")
	if !ok {
		t.Fatal("clash factory not registered")
	}
	if err := trialGenerate(factory, factory.DefaultConfig()); err != nil {
		t.Fatalf("default config must trial-generate: %v", err)
	}
	if err := trialGenerate(factory, []byte(`{"template":`)); err == nil {
		t.Fatal("malformed config must fail trial generation")
	}
	if err := trialGenerate(factory, []byte(`{"template":"{{ .Missing }}"}`)); err == nil {
		t.Fatal("template referencing a missing field must fail trial generation")
	}
}
