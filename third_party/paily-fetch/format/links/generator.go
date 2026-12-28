package links

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// preference constants
const (
	prefV2rayN       = "v2rayn"
	prefSubconverter = "subconverter"
)

// ErrNoLinksEmitted means at least one non-skipped node was pushed,
// but none could be encoded.
var ErrNoLinksEmitted = errors.New("no links emitted")

// skipTypes are types that have no standard link format.
var skipTypes = map[string]bool{
	"masque":      true,
	"snell":       true,
	"ssh":         true,
	"trusttunnel": true,
}

// linksEntry holds the clash map and output name for deferred link generation.
type linksEntry struct {
	raw  map[string]any
	name string
}

// Generator implements format.FormatGenerator for the links output format.
// Links are generated lazily in Generate() so that FormatConfig preference
// changes are free (no re-Push needed).
type Generator struct {
	entries      []linksEntry
	pushed       int
	emitted      int
	emittedNames []string
}

var _ format.FormatGenerator = (*Generator)(nil)

// Push defers link generation; only stores the clash map + resolved name.
// Unsupported protocols are logged and skipped.
func (g *Generator) Push(n *node.ProxyNode, name string) {
	resolvedName := name
	if resolvedName == "" {
		resolvedName = n.Name()
	}
	if skipTypes[n.Type()] {
		// log.Printf("[SKIP][format/links] %q (%s): no standard link format", resolvedName, n.Type())
		return
	}
	// Only link-capable pushes participate in the all-failed error and its
	// pushed count; skipped-only selections generate an empty subscription.
	g.pushed++
	g.entries = append(g.entries, linksEntry{raw: n.ClashMap(), name: resolvedName})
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

// Generate encodes all pushed entries to link strings according to the FormatConfig.
// The output is one link per line.
func (g *Generator) Generate(cfg format.FormatConfig) ([]byte, error) {
	pref := prefV2rayN
	if len(cfg) > 0 {
		if !strings.HasPrefix(strings.TrimSpace(string(cfg)), "{") {
			// B-11: reject non-object configs instead of silently using defaults.
			return nil, fmt.Errorf("links generator: config must be an object")
		}
		var conf struct {
			Default string `json:"default"`
		}
		if err := rejectDuplicateConfigKeys(string(cfg)); err != nil {
			return nil, fmt.Errorf("links generator: parse config: %w", err)
		}
		// A stored config that does not decode is an error, not a silent fall
		// back to the v2rayN preference: the operator set a preference and the
		// subscription would ignore it without saying so.
		decoder := json.NewDecoder(strings.NewReader(string(cfg)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&conf); err != nil {
			return nil, fmt.Errorf("links generator: parse config: %w", err)
		}
		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			if err == nil {
				err = fmt.Errorf("multiple JSON values")
			}
			return nil, fmt.Errorf("links generator: parse config: %w", err)
		}
		if conf.Default != "" {
			if conf.Default != prefV2rayN && conf.Default != prefSubconverter {
				return nil, fmt.Errorf("links generator: invalid default preference %q", conf.Default)
			}
			pref = conf.Default
		}
	}

	out := make([]string, 0, len(g.entries))
	g.emittedNames = g.emittedNames[:0]
	for _, e := range g.entries {
		link, ok := emitLink(e.raw, e.name, pref)
		if !ok {
			// ptype, _ := e.raw["type"].(string)
			// log.Printf("[SKIP][format/links] %q (%s): no standard link format", e.name, ptype)
			continue
		}
		out = append(out, link)
		g.emittedNames = append(g.emittedNames, e.name)
	}
	g.emitted = len(out)
	if g.pushed > 0 && g.emitted == 0 {
		return nil, fmt.Errorf("links generator: %w (pushed=%d, emitted=%d)", ErrNoLinksEmitted, g.pushed, g.emitted)
	}
	return []byte(strings.Join(out, "\n")), nil
}

// EntryCount counts successfully encoded links after Generate.
func (g *Generator) EntryCount() int { return g.emitted }

// EmittedNames returns the output names of entries that actually encoded
// during the last Generate, so callers can account served entries by real
// emission rather than by Push (friend item 09 tail).
func (g *Generator) EmittedNames() []string {
	return append([]string(nil), g.emittedNames...)
}

// pinUnrepresentableTypes are the TLS-capable protocols whose link format
// has no certificate-pin parameter. This mirrors sing-box's
// tlsOutboundUsable gate: a clash "fingerprint" is a DER certificate pin,
// and emitting the node without it silently downgrades the client's
// authentication to ordinary CA verification (or none, with
// skip-cert-verify). Hysteria2 is absent because hy2 links carry the pin
// as pinSHA256; non-TLS protocols ignore the field, as in sing-box.
//
// The gate only applies when TLS is actually in play: trojan, hysteria,
// tuic and anytls are always TLS, but a vmess/vless/http node with TLS
// off (and no Reality) never presents a certificate, so a stray
// fingerprint is dead weight — dropping the whole node for it lost a
// usable plaintext entry.
var pinUnrepresentableTypes = map[string]bool{
	"vmess": true, "vless": true, "trojan": true, "hysteria": true,
	"tuic": true, "anytls": true, "http": true,
}

var pinAlwaysTLSTypes = map[string]bool{
	"trojan": true, "hysteria": true, "tuic": true, "anytls": true,
}

func pinGateApplies(clash map[string]any, ptype string) bool {
	if !pinUnrepresentableTypes[ptype] || lStr(clash, "fingerprint") == "" {
		return false
	}
	return pinAlwaysTLSTypes[ptype] || lBool(clash, "tls") || realityOptsPresent(clash)
}

// emitLink dispatches to the per-protocol emit function.
// Returns (link, true) on success or ("", false) when the protocol has no link format.
func emitLink(clash map[string]any, name, pref string) (string, bool) {
	ptype, _ := clash["type"].(string)
	if pinGateApplies(clash, ptype) {
		return "", false
	}
	switch ptype {
	case "vmess":
		return emitVMess(clash, name, pref)
	case "vless":
		return emitVLESS(clash, name)
	case "trojan":
		return emitTrojan(clash, name)
	case "ss":
		return emitSS(clash, name)
	case "ssr":
		return emitSSR(clash, name)
	case "hysteria":
		return emitHysteria(clash, name)
	case "hysteria2":
		return emitHysteria2(clash, name, pref)
	case "tuic":
		return emitTUIC(clash, name)
	case "wireguard":
		return emitWireGuard(clash, name)
	case "socks5":
		return emitSOCKS(clash, name)
	case "http":
		return emitHTTP(clash, name)
	case "anytls":
		return emitAnyTLS(clash, name)
	case "mieru":
		return emitMieru(clash, name)
	case "sudoku":
		return emitSudoku(clash, name)
	default:
		return "", false
	}
}
