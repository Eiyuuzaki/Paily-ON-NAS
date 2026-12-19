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

// configConflicts lists source config keys whose target row already holds a
// different value. Only the value is compared: descriptions are code-owned
// (syncConfigDocs rewrites them at startup) and timestamps are not content.
func configConflicts(src, dst []model.Config) []string {
	existing := make(map[string]string, len(dst))
	for _, c := range dst {
		existing[c.Key] = c.Value
	}
	var conflicts []string
	for _, c := range src {
		if v, ok := existing[c.Key]; ok && v != c.Value {
			conflicts = append(conflicts, c.Key)
		}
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
