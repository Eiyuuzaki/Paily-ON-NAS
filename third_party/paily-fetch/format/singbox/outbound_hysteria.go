package singbox

// toSingboxHysteria converts a clash Hysteria V1 proxy map to a sing-box hysteria outbound.
// The caller has already filtered out wechat-video obfs and faketcp protocol.
func toSingboxHysteria(clash map[string]any, tag string) map[string]any {
	if !outboundUsable(clash) || !realityUsable(clash) {
		return nil
	}
	up, upOK := clashMbps(clash, "up")
	down, downOK := clashMbps(clash, "down")
	if !upOK || !downOK {
		return nil
	}
	ob := map[string]any{
		"type":        "hysteria",
		"tag":         tag,
		"server":      clashStr(clash, "server"),
		"server_port": clashInt(clash, "port"),
	}

	if authStr := clashStr(clash, "auth-str"); authStr != "" {
		ob["auth_str"] = authStr
	}

	// up_mbps/down_mbps are required by sing-box; roundedMbps keeps a
	// sub-1 Mbps value from rounding away to a missing field.
	ob["up_mbps"] = roundedMbps(up)
	ob["down_mbps"] = roundedMbps(down)
	if raw, exists := clash["hop-interval"]; exists {
		interval, ok := durationValue(raw)
		if !ok {
			return nil
		}
		ob["hop_interval"] = interval
	}

	if obfs := clashStr(clash, "obfs"); obfs != "" {
		ob["obfs"] = obfs
	}

	// Port hopping
	if ports := clashStr(clash, "ports"); ports != "" {
		parsed, ok := sbServerPorts(ports)
		if !ok {
			return nil
		}
		ob["server_ports"] = parsed
		delete(ob, "server_port")
	}

	// TLS (Hysteria always uses TLS)
	ob["tls"] = sbTLSAlways(clash, "sni")

	return ob
}
