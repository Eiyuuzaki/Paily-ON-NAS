package singbox

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// toSingboxSS converts a clash Shadowsocks proxy map to a sing-box shadowsocks outbound.
// Unsupported methods and plugins are rejected rather than silently downgraded.
func toSingboxSS(clash map[string]any, tag string) map[string]any {
	method := clashStr(clash, "cipher")
	// sing-box accepts these registered methods and "none". An unsupported
	// method rejects the entire configuration, so this allowlist must stay
	// synchronized with the upstream MethodList values in sing-shadowsocks2
	// v0.2.7 whenever that dependency changes.
	switch method {
	case "none",
		// shadowaead.MethodList (sing-shadowsocks2 v0.2.7).
		"aes-128-gcm", "aes-192-gcm", "aes-256-gcm",
		"chacha20-ietf-poly1305", "xchacha20-ietf-poly1305",
		"chacha8-ietf-poly1305", "xchacha8-ietf-poly1305",
		"rabbit128-poly1305",
		"aes-128-ccm", "aes-192-ccm", "aes-256-ccm",
		"aes-128-gcm-siv", "aes-256-gcm-siv",
		"aegis-128l", "aegis-256",
		"aez-384", "deoxys-ii-256-128",
		"lea-128-gcm", "lea-192-gcm", "lea-256-gcm",
		"ascon128", "ascon128a",

		// shadowaead_2022.MethodList (sing-shadowsocks2 v0.2.7).
		"2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm",
		"2022-blake3-chacha20-poly1305",
		"2022-blake3-chacha8-poly1305",
		"2022-blake3-aes-128-ccm", "2022-blake3-aes-256-ccm",

		// shadowstream.MethodList (sing-shadowsocks2 v0.2.7).
		"aes-128-ctr", "aes-192-ctr", "aes-256-ctr",
		"aes-128-cfb", "aes-192-cfb", "aes-256-cfb",
		"rc4-md5", "chacha20-ietf", "xchacha20", "chacha20":
	default:
		return nil
	}
	if !outboundUsable(clash) || (method != "none" && clashStr(clash, "password") == "") {
		return nil
	}
	plugin := clashStr(clash, "plugin")
	opts := clashMap(clash, "plugin-opts")
	mode := clashStr(opts, "mode")
	rawMode, hasMode := opts["mode"]
	hasMode = hasMode && rawMode != nil
	switch plugin {
	case "":
	case "obfs", "obfs-local":
		if hasMode && mode != "http" && mode != "tls" {
			return nil
		}
	case "v2ray-plugin":
		if hasMode && mode != "websocket" && mode != "quic" {
			return nil
		}
	default:
		return nil
	}
	ob := map[string]any{
		"type":        "shadowsocks",
		"tag":         tag,
		"server":      clashStr(clash, "server"),
		"server_port": clashInt(clash, "port"),
		"method":      method,
		"password":    clashStr(clash, "password"),
	}

	udpOverTCP := clashBool(clash, "udp-over-tcp")
	mux, muxOK := sbMultiplex(clash)
	if !muxOK {
		return nil
	}
	if udpOverTCP && mux != nil {
		return nil
	}
	if udpOverTCP {
		version, valid := 1, true
		if raw, exists := clash["udp-over-tcp-version"]; exists && raw != nil {
			version, valid = integerValue(raw)
		}
		if valid && (version == 1 || version == 2) {
			ob["udp_over_tcp"] = map[string]any{"enabled": true, "version": version}
		}
	}
	if clashExplicitFalse(clash, "udp") {
		ob["network"] = "tcp"
	}
	if mux != nil {
		ob["multiplex"] = mux
	}

	if plugin == "" {
		return ob
	}

	// Map clash plugin name to sing-box plugin name
	sbPlugin := plugin
	if plugin == "obfs" {
		sbPlugin = "obfs-local"
	}
	ob["plugin"] = sbPlugin

	// Build plugin_opts string from clash plugin-opts map
	if opts != nil {
		ob["plugin_opts"] = ssPluginOptsString(plugin, opts)
	}

	return ob
}

// ssPluginOptsString converts clash plugin-opts map to the option string expected by sing-box.
func ssPluginOptsString(plugin string, opts map[string]any) string {
	switch plugin {
	case "obfs", "obfs-local":
		// "obfs=http;obfs-host=www.example.com"
		parts := []string{}
		if mode := clashStr(opts, "mode"); mode != "" {
			parts = append(parts, "obfs="+mode)
		}
		if host := clashStr(opts, "host"); host != "" {
			parts = append(parts, "obfs-host="+host)
		}
		return strings.Join(parts, ";")

	case "v2ray-plugin":
		// "mode=websocket;host=...;path=...;tls;mux=..."
		parts := []string{}
		if mode := clashStr(opts, "mode"); mode != "" {
			parts = append(parts, "mode="+mode)
		}
		if host := clashStr(opts, "host"); host != "" {
			parts = append(parts, "host="+host)
		}
		if path := clashStr(opts, "path"); path != "" {
			parts = append(parts, "path="+path)
		}
		if clashBool(opts, "tls") {
			parts = append(parts, "tls")
		}
		if mux := clashBool(opts, "mux"); mux {
			parts = append(parts, "mux=8")
		}
		return strings.Join(parts, ";")
	}
	keys := make([]string, 0, len(opts))
	for key := range opts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value := opts[key]
		switch value := value.(type) {
		case bool:
			parts = append(parts, key+"="+strconv.FormatBool(value))
		case float64:
			if value == float64(int64(value)) {
				parts = append(parts, key+"="+strconv.FormatInt(int64(value), 10))
			} else {
				parts = append(parts, key+"="+fmt.Sprint(value))
			}
		case string:
			parts = append(parts, key+"="+value)
		default:
			parts = append(parts, key+"="+fmt.Sprint(value))
		}
	}
	return strings.Join(parts, ";")
}
