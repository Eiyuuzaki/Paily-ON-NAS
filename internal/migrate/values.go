package migrate

import (
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

const conflictDisplayLimit = 10

// readOnlyDSN builds a file: URI that opens the source SQLite database
// read-only. The path is made absolute and URL-escaped so spaces and '#'
// in directory names cannot corrupt the URI.
func readOnlyDSN(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("empty source path")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	absolute = filepath.ToSlash(absolute)
	if !strings.HasPrefix(absolute, "/") {
		absolute = "/" + absolute
	}
	uri := url.URL{
		Scheme:   "file",
		Path:     absolute,
		RawQuery: url.Values{"mode": {"ro"}}.Encode(),
	}
	return uri.String(), nil
}

// canonicalConfigKey duplicates internal/db/db.go's renamedConfigs because
// importing db here would create an import cycle. Keep these aliases in sync:
// without canonicalisation a source row under a retired key and a target row
// under its new name never compare equal, the migration inserts the retired
// key, and startup's migrateRenamedConfigs then deletes it in favour of the
// target value — the migrated value is silently discarded (R5).
func canonicalConfigKey(key string) string {
	switch key {
	case "max_distribute":
		return "dist_max_nodes"
	case "region_other_max":
		return "dist_region_other_max"
	case "profile_update_interval":
		return "dist_profile_update_interval"
	default:
		return key
	}
}

// configConflicts lists canonical config keys whose source and target rows
// (under either spelling) hold different values, including a source that
// carries both spellings with different values. Only values are compared:
// descriptions are code-owned (syncConfigDocs rewrites them at startup) and
// timestamps are not content.
func configConflicts(src, dst []model.Config) []string {
	sourceValues := make(map[string]string, len(src))
	conflicting := make(map[string]struct{})
	for _, c := range src {
		key := canonicalConfigKey(c.Key)
		if v, ok := sourceValues[key]; ok && v != c.Value {
			conflicting[key] = struct{}{}
		}
		sourceValues[key] = c.Value
	}
	for _, c := range dst {
		key := canonicalConfigKey(c.Key)
		if v, ok := sourceValues[key]; ok && v != c.Value {
			conflicting[key] = struct{}{}
		}
	}
	var conflicts []string
	for key := range conflicting {
		conflicts = append(conflicts, key)
	}
	slices.Sort(conflicts)
	return conflicts
}

// formatConflicts lists source format names whose target row already holds
// a different config document.
func formatConflicts(src, dst []model.FormatConfig) []string {
	existing := make(map[string]string, len(dst))
	for _, f := range dst {
		existing[f.FormatName] = f.Config
	}
	var conflicts []string
	for _, f := range src {
		if v, ok := existing[f.FormatName]; ok && v != f.Config {
			conflicts = append(conflicts, f.FormatName)
		}
	}
	slices.Sort(conflicts)
	return conflicts
}

func conflictError(table string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	shown := keys[:min(len(keys), conflictDisplayLimit)]
	return fmt.Errorf("target %s already holds different values for %q (total %d, showing %d); migrate into an empty target (先迁移、后启动) or clear those target rows first",
		table, shown, len(keys), len(shown))
}
