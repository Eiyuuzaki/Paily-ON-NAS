package singbox

import (
	"strconv"
	"time"
)

// toSingboxTUIC converts a clash TUIC V5 proxy map to a sing-box tuic outbound.
// The caller has already filtered out TUIC V4 (token-only) entries.
func toSingboxTUIC(clash map[string]any, tag string) map[string]any {
	if !tlsOutboundUsable(clash) || !validUUID(clashStr(clash, "uuid")) || clashStr(clash, "password") == "" || !realityUsable(clash) {
		return nil
	}
	ob := map[string]any{
		"type":        "tuic",
		"tag":         tag,
		"server":      clashStr(clash, "server"),
		"server_port": clashInt(clash, "port"),
		"uuid":        clashStr(clash, "uuid"),
		"password":    clashStr(clash, "password"),
	}

	// clash: congestion-controller → singbox: congestion_control
	if cc := clashStr(clash, "congestion-controller"); cc == "cubic" || cc == "new_reno" || cc == "bbr" {
		ob["congestion_control"] = cc
	}

	// clash: udp-relay-mode → singbox: udp_relay_mode
	udpStream := clashBool(clash, "udp-over-stream")
	if udpMode := clashStr(clash, "udp-relay-mode"); !udpStream && (udpMode == "native" || udpMode == "quic") {
		ob["udp_relay_mode"] = udpMode
	}
	if udpStream {
		ob["udp_over_stream"] = true
	}
	if clashBool(clash, "reduce-rtt") {
		ob["zero_rtt_handshake"] = true
	}
	if raw, exists := clash["heartbeat-interval"]; exists && raw != nil {
		if heartbeat := tuicHeartbeat(raw); heartbeat != "" {
			ob["heartbeat"] = heartbeat
		}
	}

	// TLS (TUIC always uses TLS)
	ob["tls"] = sbTLSAlways(clash, "sni")

	return ob
}

// TUIC's bare integers are milliseconds, unlike durationValue's seconds.
// Zero and invalid optional values leave the protocol default in effect.
func tuicHeartbeat(raw any) string {
	var ms int64
	switch value := raw.(type) {
	case int:
		ms = int64(value)
	case int64:
		ms = value
	case float64:
		if value != float64(int64(value)) {
			return ""
		}
		ms = int64(value)
	case string:
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			ms = n
		} else {
			d, err := time.ParseDuration(value)
			if err != nil || d <= 0 {
				return ""
			}
			return value
		}
	default:
		return ""
	}
	if ms <= 0 {
		return ""
	}
	heartbeat := strconv.FormatInt(ms, 10) + "ms"
	if _, err := time.ParseDuration(heartbeat); err != nil {
		return ""
	}
	return heartbeat
}
