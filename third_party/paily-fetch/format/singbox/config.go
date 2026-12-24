package singbox

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
)

// Config holds generation options for the sing-box output format.
// When Template is non-empty it must be a complete sing-box JSON configuration.
// The generator will:
//   - keep all management outbounds from the template (selector, urltest, direct,
//     dns, block, tproxy, redirect, tun, sniffer),
//   - discard any proxy outbounds already in the template (they are replaced),
//   - append every pushed proxy tag to the "outbounds" list of every selector and
//     urltest outbound, and
//   - assemble the final outbounds array as:
//     [selector/urltest outbounds] + [pushed proxy outbounds] + [direct/other infra].
//
// When Template is empty the generator emits a plain {"outbounds": [...]} document.
type Config struct {
	Template string `json:"template,omitempty"`
}

// rejectDuplicateConfigKeys rejects repeated top-level keys, including case
// variants that Go's field matching would fold onto the same field (R18 B-7):
// {"default":"subconverter","Default":""} must not silently override the
// operator's setting. A single case-variant key keeps its previous meaning.
func rejectDuplicateConfigKeys(raw string) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') {
		return nil // Not an object; the caller's shape check reports it.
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
// would drop the stored template and emit a bare document without its
// selectors, routing rules and dns block, and the subscription itself would
// still look healthy to the operator.
func parseConfig(raw format.FormatConfig) (Config, error) {
	if len(raw) == 0 {
		return Config{}, nil
	}
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return Config{}, fmt.Errorf("sing-box config must be a JSON object")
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

// managementTypes are sing-box outbound types that represent routing/management
// constructs. These are preserved from the template; everything else is replaced
// by the pushed proxy outbounds.
var managementTypes = map[string]bool{
	"selector": true,
	"urltest":  true,
	"direct":   true,
	"dns":      true,
	"block":    true,
	"tproxy":   true,
	"redirect": true,
	"tun":      true,
	"sniffer":  true,
}
