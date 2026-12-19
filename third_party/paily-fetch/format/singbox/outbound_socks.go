package singbox

// toSingboxSOCKS converts a clash socks5 proxy map to a sing-box socks outbound.
func toSingboxSOCKS(clash map[string]any, tag string) map[string]any {
	if !outboundUsable(clash) {
		return nil
	}
	// sing-box's socks schema has no tls field; TLS-over-SOCKS is unsupported.
	// Ignore TLS/Reality input: emitting tls rejects the entire configuration.
	ob := map[string]any{
		"type":        "socks",
		"tag":         tag,
		"server":      clashStr(clash, "server"),
		"server_port": clashInt(clash, "port"),
		"version":     "5",
	}

	if user := clashStr(clash, "username"); user != "" {
		ob["username"] = user
	}
	if pass := clashStr(clash, "password"); pass != "" {
		ob["password"] = pass
	}

	return ob
}
