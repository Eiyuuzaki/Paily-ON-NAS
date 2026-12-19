package singbox

// toSingboxAnyTLS converts a clash anytls proxy map to a sing-box anytls outbound.
// AnyTLS is supported in sing-box 1.12+.
func toSingboxAnyTLS(clash map[string]any, tag string) map[string]any {
	if !outboundUsable(clash) || clashStr(clash, "password") == "" || !realityUsable(clash) {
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
		if raw, exists := clash[source]; exists {
			duration, ok := durationValue(raw)
			if !ok {
				return nil
			}
			ob[target] = duration
		}
	}
	if _, exists := clash["min-idle-session"]; exists {
		value := clashInt(clash, "min-idle-session")
		if value <= 0 {
			return nil
		}
		ob["min_idle_session"] = value
	}

	return ob
}
