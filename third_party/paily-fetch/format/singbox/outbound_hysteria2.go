package singbox

// toSingboxHysteria2 converts a clash Hysteria2 proxy map to a sing-box hysteria2 outbound.
func toSingboxHysteria2(clash map[string]any, tag string) map[string]any {
	if !outboundUsable(clash) || clashStr(clash, "password") == "" || !realityUsable(clash) {
		return nil
	}
	ob := map[string]any{
		"type":        "hysteria2",
		"tag":         tag,
		"server":      clashStr(clash, "server"),
		"server_port": clashInt(clash, "port"),
		"password":    clashStr(clash, "password"),
	}

	if raw, exists := clash["hop-interval"]; exists {
		interval, ok := durationValue(raw)
		if !ok {
			return nil
		}
		ob["hop_interval"] = interval
	}
	if network := clashStr(clash, "network"); network != "" {
		if network != "tcp" && network != "udp" {
			return nil
		}
		ob["network"] = network
	}

	// OBFS — clash: obfs (type string) + obfs-password; singbox: obfs object
	if obfsType := clashStr(clash, "obfs"); obfsType != "" {
		if obfsType != "salamander" && obfsType != "gecko" {
			return nil
		}
		obfsObj := map[string]any{"type": obfsType}
		if obfsPass := clashStr(clash, "obfs-password"); obfsPass != "" {
			obfsObj["password"] = obfsPass
		}
		if obfsType == "gecko" {
			if size := clashInt(clash, "obfs-min-packet-size"); size > 0 {
				obfsObj["min_packet_size"] = size
			}
			if size := clashInt(clash, "obfs-max-packet-size"); size > 0 {
				obfsObj["max_packet_size"] = size
			}
		}
		ob["obfs"] = obfsObj
	}

	if up, ok := clashMbps(clash, "up"); ok {
		ob["up_mbps"] = roundedMbps(up)
	}
	if down, ok := clashMbps(clash, "down"); ok {
		ob["down_mbps"] = roundedMbps(down)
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

	// TLS (Hysteria2 always uses TLS)
	ob["tls"] = sbTLSAlways(clash, "sni")

	return ob
}
