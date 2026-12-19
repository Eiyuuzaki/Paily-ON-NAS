package singbox

import (
	"encoding/pem"
	"strconv"
	"strings"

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

func realityUsable(clash map[string]any) bool {
	opts := clashMap(clash, "reality-opts")
	return opts == nil || clashStr(opts, "public-key") != ""
}

func outboundUsable(clash map[string]any) bool {
	// A DER certificate pin cannot be expressed as a sing-box SPKI pin.
	return validServerPort(clash) && clashStr(clash, "fingerprint") == ""
}

// ─── TLS / transport helpers ──────────────────────────────────────────────────

// sbTLS builds a sing-box tls object from a clash proxy map.
// sniKey is the clash field name for SNI ("servername" for VMess/VLESS, "sni" for others).
// Returns nil if TLS is disabled and Reality is absent.
func sbTLS(clash map[string]any, sniKey string) map[string]any {
	if !clashBool(clash, "tls") && clashMap(clash, "reality-opts") == nil {
		return nil
	}
	return sbTLSAlways(clash, sniKey)
}

// sbTLSAlways builds TLS options even when the input omits the tls flag.
// Used for protocols that always use TLS (Trojan, TUIC, Hysteria, AnyTLS).
func sbTLSAlways(clash map[string]any, sniKey string) map[string]any {
	tls := map[string]any{"enabled": true}

	if sni := clashStr(clash, sniKey); sni != "" {
		tls["server_name"] = sni
	}
	if clashBool(clash, "skip-cert-verify") {
		tls["insecure"] = true
	}
	if alpn := clashStringSlice(clash, "alpn"); len(alpn) > 0 {
		tls["alpn"] = alpn
	}
	if fp := clashStr(clash, "client-fingerprint"); fp != "" {
		tls["utls"] = map[string]any{"enabled": true, "fingerprint": fp}
	} else if clashMap(clash, "reality-opts") != nil {
		// Reality requires uTLS even when no client fingerprint was supplied.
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
	if ro := clashMap(clash, "reality-opts"); ro != nil {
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

// sbTransport builds a sing-box transport object from clash network/opts fields.
// The bool distinguishes unsupported transports from a plain TCP connection.
func sbTransport(clash map[string]any, tlsEnabled bool) (map[string]any, bool) {
	network := clashStr(clash, "network")
	switch network {
	case "", "tcp":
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
			if path := clashStr(wsOpts, "path"); path != "" {
				t["path"] = path
			}
			if hdrs := clashMap(wsOpts, "headers"); hdrs != nil {
				copied := map[string]any{}
				for k, v := range hdrs {
					if t["type"] == "httpupgrade" && strings.EqualFold(k, "Host") {
						if host, ok := v.(string); ok && host != "" {
							t["host"] = host
						}
						continue
					}
					copied[k] = v
				}
				if len(copied) > 0 && t["type"] != "httpupgrade" {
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
			_ = clashStr(grpcOpts, "grpc-mode")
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

func sbMultiplex(clash map[string]any) map[string]any {
	smux := clashMap(clash, "smux")
	if smux == nil || !clashBool(smux, "enabled") {
		return nil
	}
	mux := map[string]any{"enabled": true}
	if protocol := clashStr(smux, "protocol"); protocol != "" {
		mux["protocol"] = protocol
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
		brutal := map[string]any{"enabled": true}
		if up := clashInt(brutalOpts, "up"); up > 0 {
			brutal["up_mbps"] = up
		}
		if down := clashInt(brutalOpts, "down"); down > 0 {
			brutal["down_mbps"] = down
		}
		mux["brutal"] = brutal
	}
	return mux
}

// ─── mbps parsing ─────────────────────────────────────────────────────────────

// parseMbps parses a bandwidth string like "10 Mbps", "10mbps", or "10" to int.
func parseMbps(s string) int {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.ToLower(s), " mbps")
	s = strings.TrimSuffix(s, "mbps")
	s = strings.TrimSpace(s)
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int(f)
	}
	return 0
}
