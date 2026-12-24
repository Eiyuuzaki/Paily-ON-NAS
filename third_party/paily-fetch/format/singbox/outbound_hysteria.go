package singbox

// toSingboxHysteria converts a clash Hysteria V1 proxy map to a sing-box hysteria outbound.
// The caller has already filtered out wechat-video obfs and faketcp protocol.
func toSingboxHysteria(clash map[string]any, tag string) map[string]any {
	if !tlsOutboundUsable(clash) || !realityUsable(clash) {
		return nil
	}
	up, upOK := clashMbps(clash, "up")
	down, downOK := clashMbps(clash, "down")
	if !upOK || !downOK {
		return nil
	}
	upMbps, upMbpsOK := roundedMbps(up)
	downMbps, downMbpsOK := roundedMbps(down)
	if !upMbpsOK || !downMbpsOK {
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
	ob["up_mbps"] = upMbps
	ob["down_mbps"] = downMbps
	if raw, exists := clash["hop-interval"]; exists && raw != nil {
		if interval, ok := durationValue(raw); ok {
			ob["hop_interval"] = interval
		}
	}

	if obfs := clashStr(clash, "obfs"); obfs != "" {
		ob["obfs"] = obfs
	}

	// Port hopping is optional; keep the validated server_port if parsing fails.
	// Replace it only after the complete ports expression has been validated.
	if ports := clashStr(clash, "ports"); ports != "" {
		if parsed, ok := sbServerPorts(ports); ok {
			ob["server_ports"] = parsed
			delete(ob, "server_port")
		}
	}

	// TLS (Hysteria always uses TLS)
	ob["tls"] = sbTLSAlways(clash, "sni")

	return ob
}
