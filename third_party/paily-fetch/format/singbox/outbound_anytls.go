package singbox

// toSingboxAnyTLS converts a clash anytls proxy map to a sing-box anytls outbound.
// AnyTLS is supported in sing-box 1.12+.
func toSingboxAnyTLS(clash map[string]any, tag string) map[string]any {
	if !tlsOutboundUsable(clash) || clashStr(clash, "password") == "" || !realityUsable(clash) {
		return nil
	}
	ob := map[string]any{
		"type":        "anytls",
		"tag":         tag,
		"server":      clashStr(clash, "server"),
		"server_port": clashInt(clash, "port"),
		"password":    clashStr(clash, "password"),
	}

	// AnyTLS always uses TLS
	ob["tls"] = sbTLSAlways(clash, "sni")
	for source, target := range map[string]string{
		"idle-session-check-interval": "idle_session_check_interval",
		"idle-session-timeout":        "idle_session_timeout",
	} {
		// Invalid optional tuning leaves sing-box's default in effect.
		if raw, exists := clash[source]; exists && raw != nil {
			if duration, ok := durationValue(raw); ok {
				ob[target] = duration
			}
		}
	}
	if raw, exists := clash["min-idle-session"]; exists && raw != nil {
		if value, ok := integerValue(raw); ok && value > 0 {
			ob["min_idle_session"] = value
		}
	}

	return ob
}
