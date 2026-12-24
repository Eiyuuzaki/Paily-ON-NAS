package singbox

import (
	"encoding/pem"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// ─── clash map accessors ──────────────────────────────────────────────────────

// clashStr returns the string value for key in m, or "" if absent or wrong type.
func clashStr(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

// clashInt returns the int value for key in m, handling int/float64/string types.
func clashInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case float64:
		return int(v)
	case int64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}

// clashBool returns the bool value for key in m.
func clashBool(m map[string]any, key string) bool {
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1"
	}
	return false
}

// clashStringSlice converts a clash []any or []string value to []string.
func clashStringSlice(m map[string]any, key string) []string {
	v, ok := m[key]
	if !ok {
		return nil
	}
	switch val := v.(type) {
	case []string:
		return val
	case []any:
		result := make([]string, 0, len(val))
		for _, item := range val {
			if s, ok := item.(string); ok {
				result = append(result, s)
			}
		}
		return result
	}
	return nil
}

// clashMap returns the map[string]any value for key, or nil.
func clashMap(m map[string]any, key string) map[string]any {
	v, ok := m[key]
	if !ok {
		return nil
	}
	sub, _ := v.(map[string]any)
	return sub
}

// clashExplicitFalse distinguishes an explicit UDP opt-out from an omitted field.
func clashExplicitFalse(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok {
		return false
	}
	switch value := v.(type) {
	case bool:
		return !value
	case string:
		return value == "false" || value == "0"
	}
	return false
}

// validServerPort rejects values that would be truncated by clashInt.
func validServerPort(clash map[string]any) bool {
	port := clashInt(clash, "port")
	if strings.TrimSpace(clashStr(clash, "server")) == "" || port < 1 || port > 65535 {
		return false
	}
	switch value := clash["port"].(type) {
	case float64:
		return value == float64(port)
	case int64:
		return value == int64(port)
	case int, string:
		return true
	default:
		return false
	}
}

// sbServerPorts converts a clash ports string to sing-box server_ports form.
func sbServerPorts(raw string) ([]string, bool) {
	ports := make([]string, 0)
	seen := make(map[string]bool)
	for _, item := range strings.Split(raw, ",") {
		parts := strings.Split(strings.ReplaceAll(strings.TrimSpace(item), "-", ":"), ":")
		if len(parts) > 2 {
			return nil, false
		}
		// Parse unsigned 16-bit decimals to reject signs and out-of-range ports.
		start, err := strconv.ParseUint(parts[0], 10, 16)
		if err != nil || start == 0 {
			return nil, false
		}
		port := strconv.FormatUint(start, 10)
		if len(parts) == 2 {
			end, err := strconv.ParseUint(parts[1], 10, 16)
			if err != nil || end == 0 || start > end {
				return nil, false
			}
			port += ":" + strconv.FormatUint(end, 10)
		}
		if !seen[port] {
			seen[port] = true
			ports = append(ports, port)
		}
	}
	return ports, true
}

func validUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if s[i] != '-' {
				return false
			}
			continue
		}
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// realityOpts treats empty native options as absent, so they neither require a
// public key nor implicitly enable TLS, uTLS or Reality.
func realityOpts(clash map[string]any) map[string]any {
	opts := clashMap(clash, "reality-opts")
	if len(opts) == 0 {
		return nil
	}
	return opts
}

func realityOptsPresent(clash map[string]any) bool {
	opts, ok := clash["reality-opts"]
	if !ok || opts == nil {
		return false
	}
	switch v := opts.(type) {
	case string:
		return strings.TrimSpace(v) != ""
	case map[string]any:
		return len(v) > 0
	default:
		return true
	}
}

func realityOptsMalformed(clash map[string]any) bool {
	_, ok := clash["reality-opts"].(map[string]any)
	return realityOptsPresent(clash) && !ok
}

func realityUsable(clash map[string]any) bool {
	if realityOptsMalformed(clash) {
		return false
	}
	opts := realityOpts(clash)
	return opts == nil || clashStr(opts, "public-key") != ""
}

func outboundUsable(clash map[string]any) bool {
	return validServerPort(clash)
}

func tlsOutboundUsable(clash map[string]any) bool {
	// A DER certificate pin cannot be expressed as a sing-box SPKI pin.
	// Only TLS-capable builders apply this gate; non-TLS outbounds ignore pins.
	return outboundUsable(clash) && clashStr(clash, "fingerprint") == ""
}

// ─── TLS / transport helpers ──────────────────────────────────────────────────

// sbTLS builds a sing-box tls object from a clash proxy map.
// sniKey is the clash field name for SNI ("servername" for VMess/VLESS, "sni" for others).
// Returns nil if TLS is disabled and Reality is absent.
func sbTLS(clash map[string]any, sniKey string) map[string]any {
	if !clashBool(clash, "tls") && realityOpts(clash) == nil {
		return nil
	}
	return sbTLSAlways(clash, sniKey)
}

// sbFingerprint maps a clash client-fingerprint to a sing-box uTLS
// fingerprint. sing-box rejects unknown fingerprints outright, so values
// outside its set map to the closest supported hello (mihomo's chrome_psk
// variants are Chrome hellos) or drop to "" (no uTLS) when unmappable.
func sbFingerprint(fp string) string {
	switch fp {
	case "chrome", "firefox", "edge", "safari", "360", "qq", "ios", "android", "random", "randomized":
		return fp
	case "chrome_psk", "chrome_psk_shuffle", "chrome_padding_psk_shuffle":
		return "chrome"
	}
	return ""
}

// sbTLSAlways builds TLS options even when the input omits the tls flag.
// Used for protocols that always use TLS (Trojan, TUIC, Hysteria, AnyTLS).
func sbTLSAlways(clash map[string]any, sniKey string) map[string]any {
	tls := map[string]any{"enabled": true}

	sni := clashStr(clash, sniKey)
	if sni == "" {
		// Some sources carry the SNI under the other convention's key
		// (vless/vmess "sni", trojan-family "servername"); losing it
		// breaks TLS verification against the dialed IP.
		alt := "servername"
		if sniKey == "servername" {
			alt = "sni"
		}
		sni = clashStr(clash, alt)
	}
	if sni != "" {
		tls["server_name"] = sni
	}
	if clashBool(clash, "skip-cert-verify") {
		tls["insecure"] = true
	}
	if clashBool(clash, "disable-sni") {
		tls["disable_sni"] = true
	}
	if alpn := clashStringSlice(clash, "alpn"); len(alpn) > 0 {
		tls["alpn"] = alpn
	}
	if fp := sbFingerprint(clashStr(clash, "client-fingerprint")); fp != "" {
		tls["utls"] = map[string]any{"enabled": true, "fingerprint": fp}
	} else if realityOpts(clash) != nil {
		// Reality requires uTLS even when no usable fingerprint was supplied.
		tls["utls"] = map[string]any{"enabled": true, "fingerprint": "chrome"}
	}
	if ech, ok := node.ExplicitECH(clash); ok {
		options := map[string]any{"enabled": ech.Enabled}
		if len(ech.Config) > 0 {
			config := pem.EncodeToMemory(&pem.Block{Type: "ECH CONFIGS", Bytes: ech.Config})
			options["config"] = []string{string(config)}
		}
		tls["ech"] = options
	}
	// Reality options
	if ro := realityOpts(clash); ro != nil {
		reality := map[string]any{"enabled": true}
		if pbk := clashStr(ro, "public-key"); pbk != "" {
			reality["public_key"] = pbk
		}
		if sid := clashStr(ro, "short-id"); sid != "" {
			reality["short_id"] = sid
		}
		if len(reality) > 0 {
			tls["reality"] = reality
		}
	}
	return tls
}

// sbHostHeaderKeys returns Host header keys in canonical-first, then byte-sorted order.
func sbHostHeaderKeys(headers map[string]any) []string {
	keys := make([]string, 0, len(headers))
	for key := range headers {
		if key != "Host" && strings.EqualFold(key, "Host") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)

	if _, ok := headers["Host"]; ok {
		keys = append([]string{"Host"}, keys...)
	}
	return keys
}

// sbTransport builds a sing-box transport object from clash network/opts fields.
// The bool distinguishes unsupported transports from a plain TCP connection.
func sbTransport(clash map[string]any, tlsEnabled bool) (map[string]any, bool) {
	network := clashStr(clash, "network")
	switch network {
	case "", "tcp":
		if httpOpts := clashMap(clash, "http-opts"); len(httpOpts) > 0 {
			return sbHTTPTransport(httpOpts)
		}
		return nil, true
	case "ws", "httpupgrade":
		t := map[string]any{"type": "ws"}
		if network == "httpupgrade" {
			t["type"] = "httpupgrade"
		}
		if wsOpts := clashMap(clash, "ws-opts"); wsOpts != nil {
			if upgrade, _ := wsOpts["v2ray-http-upgrade"].(bool); upgrade {
				t["type"] = "httpupgrade"
			}
			finalType := t["type"].(string)
			edDefault := 0
			if path := clashStr(wsOpts, "path"); path != "" {
				if finalType == "ws" {
					path, edDefault = wsPathAndEarlyData(path)
				}
				t["path"] = path
			}
			// Early data exists only on the ws transport; httpupgrade
			// paths keep their query untouched.
			if finalType == "ws" && !applyWSEarlyData(t, wsOpts, edDefault) {
				return nil, false
			}
			if hdrs := clashMap(wsOpts, "headers"); hdrs != nil {
				copied := map[string]any{}

				if finalType == "httpupgrade" {
				hostCandidates:
					for _, key := range sbHostHeaderKeys(hdrs) {
						header, ok := normalizedHeaderEntry(key, hdrs[key])
						if !ok {
							continue
						}

						switch host := header.(type) {
						case string:
							if host != "" {
								t["host"] = host
								break hostCandidates
							}
						case []string:
							if len(host) > 0 && host[0] != "" {
								t["host"] = host[0]
								break hostCandidates
							}
						}
					}
				}

				for k, v := range hdrs {
					if finalType == "httpupgrade" && strings.EqualFold(k, "Host") {
						continue
					}

					header, ok := normalizedHeaderEntry(k, v)
					if !ok {
						// Drop only this optional header, not the transport.
						continue
					}
					copied[k] = header
				}

				if len(copied) > 0 {
					t["headers"] = copied
				}
			}
		}
		return t, true

	case "http":
		return sbHTTPTransport(clashMap(clash, "http-opts"))

	case "h2":
		t := map[string]any{"type": "http"}
		if h2Opts := clashMap(clash, "h2-opts"); h2Opts != nil {
			if path := clashStr(h2Opts, "path"); path != "" {
				t["path"] = path
			}
			if hosts := clashStringSlice(h2Opts, "host"); len(hosts) > 0 {
				t["host"] = hosts
			}
		}
		return t, true

	case "grpc":
		t := map[string]any{"type": "grpc"}
		if grpcOpts := clashMap(clash, "grpc-opts"); grpcOpts != nil {
			if svc := clashStr(grpcOpts, "grpc-service-name"); svc != "" {
				t["service_name"] = svc
			}
			// sing-box grpc has no authority field; unknown fields cause the
			// entire config to be rejected. Authority is determined by TLS
			// server_name.
			// sing-box has no grpc "mode": the transport always uses the
			// gun-style bidirectional stream, unlike clash/xray where
			// grpc-mode can be "gun" or "multi". Emitting the field makes
			// sing-box 1.14+ reject the whole config with
			// `transport.mode: json: unknown field "mode"`.
			if mode := clashStr(grpcOpts, "grpc-mode"); mode != "" && mode != "gun" {
				return nil, false
			}
		}
		return t, true

	case "quic":
		if !tlsEnabled {
			return nil, false
		}
		t := map[string]any{"type": "quic"}
		return t, true

	default:
		return nil, false
	}
}

// sbMultiplex converts clash smux options. The bool is false when smux is
// enabled but cannot be expressed in sing-box (unknown protocol, or Brutal
// without both bandwidths): multiplex framing must match the server, so
// dropping it silently would emit a node that cannot connect.
func sbMultiplex(clash map[string]any) (map[string]any, bool) {
	smux := clashMap(clash, "smux")
	if smux == nil || !clashBool(smux, "enabled") {
		return nil, true
	}
	mux := map[string]any{"enabled": true}
	// Mihomo defaults to smux while sing-box defaults to h2mux; make the
	// default explicit so the framing matches the server.
	protocol := clashStr(smux, "protocol")
	if protocol == "" {
		protocol = "smux"
	}
	switch protocol {
	case "smux", "yamux", "h2mux":
		mux["protocol"] = protocol
	default:
		return nil, false
	}
	if maxConnections := clashInt(smux, "max-connections"); maxConnections > 0 {
		mux["max_connections"] = maxConnections
	}
	if minStreams := clashInt(smux, "min-streams"); minStreams > 0 {
		mux["min_streams"] = minStreams
	}
	if maxStreams := clashInt(smux, "max-streams"); maxStreams > 0 {
		mux["max_streams"] = maxStreams
	}
	if clashBool(smux, "padding") {
		mux["padding"] = true
	}
	if brutalOpts := clashMap(smux, "brutal-opts"); brutalOpts != nil && clashBool(brutalOpts, "enabled") {
		up, upOK := clashMbps(brutalOpts, "up")
		down, downOK := clashMbps(brutalOpts, "down")
		if !upOK || !downOK {
			return nil, false
		}
		upMbps, upMbpsOK := roundedMbps(up)
		downMbps, downMbpsOK := roundedMbps(down)
		if !upMbpsOK || !downMbpsOK {
			return nil, false
		}
		mux["brutal"] = map[string]any{"enabled": true, "up_mbps": upMbps, "down_mbps": downMbps}
	}
	return mux, true
}

// ─── mbps parsing ─────────────────────────────────────────────────────────────

var bandwidthPattern = regexp.MustCompile(`^([+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+))\s*([a-zA-Z]*)$`)

// parseMbps parses a bandwidth value into megabits per second.
func parseMbps(s string) float64 {
	s = strings.TrimSpace(s)
	matches := bandwidthPattern.FindStringSubmatch(s)
	if matches == nil {
		return 0
	}
	value, err := strconv.ParseFloat(matches[1], 64)
	if err != nil || value <= 0 {
		return 0
	}
	unit := strings.ToLower(matches[2])
	if unit == "" {
		return value
	}
	// Byte units carry an uppercase B before "ps" (Bps, KBps, MBps, ...);
	// bit units use lowercase b. The check must run on the original case.
	byteUnit := strings.HasSuffix(matches[2], "Bps")
	multiplier := 1.0
	switch strings.TrimSuffix(unit, "bps") {
	case "":
		multiplier = 1
	case "k":
		multiplier = 1e3
	case "m":
		multiplier = 1e6
	case "g":
		multiplier = 1e9
	case "t":
		multiplier = 1e12
	default:
		return 0
	}
	if byteUnit {
		multiplier *= 8
	}
	return value * multiplier / 1e6
}

// clashMbps accepts common YAML scalar forms without silently losing fractions.
func clashMbps(clash map[string]any, key string) (float64, bool) {
	value, ok := clash[key]
	if !ok {
		return 0, false
	}
	var parsed float64
	switch value := value.(type) {
	case string:
		parsed = parseMbps(value)
	case int:
		parsed = parseMbps(strconv.Itoa(value))
	case int64:
		parsed = parseMbps(strconv.FormatInt(value, 10))
	case float64:
		parsed = parseMbps(strconv.FormatFloat(value, 'f', -1, 64))
	default:
		return 0, false
	}
	return parsed, parsed > 0 && !math.IsInf(parsed, 0) && !math.IsNaN(parsed)
}

func roundedMbps(value float64) (int, bool) {
	rounded := math.Round(value)
	if math.IsNaN(rounded) || math.IsInf(rounded, 0) ||
		rounded < 0 || rounded >= float64(uint64(^uint(0)>>1)+1) {
		return 0, false
	}
	n := int(rounded)
	if value > 0 && n < 1 {
		return 1, true
	}
	return n, true
}

// integerValue accepts integer scalars without truncating fractional values.
// Optional integer settings must not turn malformed input into a valid value.
func integerValue(value any) (int, bool) {
	switch value := value.(type) {
	case int:
		return value, true
	case int64:
		n := int(value)
		return n, int64(n) == value
	case float64:
		n := int(value)
		return n, !math.IsNaN(value) && !math.IsInf(value, 0) && float64(n) == value
	case string:
		n, err := strconv.Atoi(value)
		return n, err == nil
	default:
		return 0, false
	}
}

// durationValue converts integer seconds or a valid duration string to sing-box form.
func durationValue(value any) (string, bool) {
	switch value := value.(type) {
	case int:
		return strconv.Itoa(value) + "s", value >= 0
	case int64:
		return strconv.FormatInt(value, 10) + "s", value >= 0
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) ||
			value < 0 || value >= float64(math.MaxInt64) ||
			value != math.Trunc(value) {
			return "", false
		}
		seconds := int64(value)
		if seconds < 0 {
			return "", false
		}
		return strconv.FormatInt(seconds, 10) + "s", true
	case string:
		value = strings.TrimSpace(value)
		if value == "" {
			return "", false
		}
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			if n < 0 {
				return "", false
			}
			return strconv.FormatInt(n, 10) + "s", true
		}
		// ParseDuration accepts signed durations; match the numeric branches.
		if d, err := time.ParseDuration(value); err != nil || d < 0 {
			return "", false
		}
		return value, true
	default:
		return "", false
	}
}
