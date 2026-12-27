package singbox

// toSingboxHTTP converts a clash http proxy map to a sing-box http outbound.
func toSingboxHTTP(clash map[string]any, tag string) map[string]any {
	if !tlsOutboundUsable(clash) || !realityUsable(clash) {
		return nil
	}
	// HTTP proxy outbounds cannot carry a V2Ray transport.
	if network := clashStr(clash, "network"); network != "" && network != "tcp" {
		return nil
	}
	ob := map[string]any{
		"type":        "http",
		"tag":         tag,
		"server":      clashStr(clash, "server"),
		"server_port": clashInt(clash, "port"),
	}

	if user := clashStr(clash, "username"); user != "" {
		ob["username"] = user
	}
	if pass := clashStr(clash, "password"); pass != "" {
		ob["password"] = pass
	}

	// Headers are optional; a non-map headers value is malformed input,
	// not "no headers" — dropping it silently changes the request.
	if value, exists := clash["headers"]; exists && value != nil {
		headers, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		{
			normalized := map[string]any{}
			for key, value := range headers {
				if header, ok := normalizedHeaderEntry(key, value); ok {
					normalized[key] = header
				}
			}
			if len(normalized) > 0 {
				ob["headers"] = normalized
			}
		}
	}

	// TLS must be carried by the outbound so the proxy receives TLS instead of plaintext.
	if tls := sbTLS(clash, "sni"); tls != nil {
		ob["tls"] = tls
	}

	return ob
}
