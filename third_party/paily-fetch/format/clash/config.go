package clash

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
)

// Config holds generation options for the clash output format.
// When Template is non-empty it must be a complete Clash YAML configuration.
// The generator will:
//   - replace the top-level "proxies" list with all pushed proxy nodes, and
//   - append every pushed node's name to the "proxies" list of every proxy-group.
//
// When Template is empty the generator emits a plain {"proxies": [...]} document.
type Config struct {
	Template string `json:"template,omitempty"`
}

// rejectDuplicateConfigKeys rejects repeated top-level keys, including case variants (R19).
func rejectDuplicateConfigKeys(raw string) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') {
		return nil
	}
	var seen []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok {
			return fmt.Errorf("expected config object key")
		}
		for _, prev := range seen {
			if strings.EqualFold(prev, key) {
				return fmt.Errorf("duplicate config key %q", key)
			}
		}
		seen = append(seen, key)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

// parseConfig deserialises a FormatConfig JSON blob into a Config.
// A nil or empty blob returns a zero-value Config (no template). A non-empty
// blob that does not decode is an error: falling back to a zero-value Config
// would drop the stored template and serve a bare document without its
// proxy-groups and rules, and the subscription itself would still look healthy
// to the operator.
func parseConfig(raw format.FormatConfig) (Config, error) {
	if len(raw) == 0 {
		return Config{}, nil
	}
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return Config{}, fmt.Errorf("clash config must be a JSON object")
	}
	if err := rejectDuplicateConfigKeys(string(raw)); err != nil {
		return Config{}, err
	}
	var c Config
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return Config{}, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("multiple JSON values")
		}
		return Config{}, err
	}
	return c, nil
}
