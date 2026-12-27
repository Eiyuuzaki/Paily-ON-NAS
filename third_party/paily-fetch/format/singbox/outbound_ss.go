package singbox

import (
	"encoding/base64"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// toSingboxSS converts a clash Shadowsocks proxy map to a sing-box shadowsocks outbound.
// Unsupported methods and plugins are rejected rather than silently downgraded.
func toSingboxSS(clash map[string]any, tag string) map[string]any {
	method := clashStr(clash, "cipher")
	// sing-box consumes this output and registers methods from
	// sagernet/sing-shadowsocks2, not the metacubex fork in go.mod. The list
	// was verified against v0.2.2 and the pseudo-version pinned by sing-box
	// v1.14.10. An unsupported method rejects the entire configuration, so
	// synchronize this allowlist when the upstream registry changes.
	switch method {
	case "none",
		// shadowaead.MethodList (sagernet/sing-shadowsocks2 v0.2.2).
		"aes-128-gcm", "aes-192-gcm", "aes-256-gcm",
		"chacha20-ietf-poly1305", "xchacha20-ietf-poly1305",

		// shadowaead_2022.MethodList (sagernet/sing-shadowsocks2 v0.2.2).
		"2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm",
		"2022-blake3-chacha20-poly1305",

		// shadowstream.MethodList (sagernet/sing-shadowsocks2 v0.2.2).
		"aes-128-ctr", "aes-192-ctr", "aes-256-ctr",
		"aes-128-cfb", "aes-192-cfb", "aes-256-cfb",
		"rc4-md5", "chacha20-ietf", "xchacha20":
	default:
		return nil
	}
	if !outboundUsable(clash) || (method != "none" && clashStr(clash, "password") == "") {
		return nil
	}
	if !ss2022PasswordValid(method, clashStr(clash, "password")) {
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
	if plugin == "v2ray-plugin" && clashBool(opts, "v2ray-http-upgrade") {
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
		version := 1
		if raw, exists := clash["udp-over-tcp-version"]; exists && raw != nil {
			var ok bool
			version, ok = integerValue(raw)
			if !ok || (version != 1 && version != 2) {
				return nil
			}
		}
		ob["udp_over_tcp"] = map[string]any{"enabled": true, "version": version}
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

func ss2022PasswordValid(method, password string) bool {
	keySize := 0
	switch method {
	case "2022-blake3-aes-128-gcm":
		keySize = 16
	case "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305":
		keySize = 32
	default:
		return true
	}
	for _, part := range strings.Split(password, ":") {
		key, err := base64.StdEncoding.DecodeString(part)
		if err != nil {
			key, err = base64.RawStdEncoding.DecodeString(part)
		}
		if err != nil || len(key) != keySize {
			return false
		}
	}
	return true
}

// ssPluginOptsString converts clash plugin-opts map to the option string expected by sing-box.
func ssPluginOptsString(plugin string, opts map[string]any) string {
	escape := func(value string) string {
		return strings.NewReplacer(`\`, `\\`, ";", `\;`, "=", `\=`).Replace(value)
	}
	option := func(key, value string) string {
		return escape(key) + "=" + escape(value)
	}
	switch plugin {
	case "obfs", "obfs-local":
		// "obfs=http;obfs-host=www.example.com"
		parts := []string{}
		if mode := clashStr(opts, "mode"); mode != "" {
			parts = append(parts, option("obfs", mode))
		}
		if host := clashStr(opts, "host"); host != "" {
			parts = append(parts, option("obfs-host", host))
		}
		return strings.Join(parts, ";")

	case "v2ray-plugin":
		// "mode=websocket;host=...;path=...;tls;mux=..."
		parts := []string{}
		if mode := clashStr(opts, "mode"); mode != "" {
			parts = append(parts, option("mode", mode))
		}
		if host := clashStr(opts, "host"); host != "" {
			parts = append(parts, option("host", host))
		}
		if path := clashStr(opts, "path"); path != "" {
			parts = append(parts, option("path", path))
		}
		if clashBool(opts, "tls") {
			parts = append(parts, "tls")
		}
		if mux := clashBool(opts, "mux"); mux {
			parts = append(parts, option("mux", "8"))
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
			parts = append(parts, option(key, strconv.FormatBool(value)))
		case float64:
			if value >= -9.007199254740992e15 && value <= 9.007199254740992e15 && value == float64(int64(value)) {
				parts = append(parts, option(key, strconv.FormatInt(int64(value), 10)))
			} else {
				parts = append(parts, option(key, fmt.Sprint(value)))
			}
		case string:
			parts = append(parts, option(key, value))
		default:
			parts = append(parts, option(key, fmt.Sprint(value)))
		}
	}
	return strings.Join(parts, ";")
}
