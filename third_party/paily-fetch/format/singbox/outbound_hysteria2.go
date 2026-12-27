package singbox

// toSingboxHysteria2 converts a clash Hysteria2 proxy map to a sing-box hysteria2 outbound.
func toSingboxHysteria2(clash map[string]any, tag string) map[string]any {
	if !tlsOutboundUsable(clash) || clashStr(clash, "password") == "" || !realityUsable(clash) {
		return nil
	}
	ob := map[string]any{
		"type":        "hysteria2",
		"tag":         tag,
		"server":      clashStr(clash, "server"),
		"server_port": clashInt(clash, "port"),
		"password":    clashStr(clash, "password"),
	}

	if raw, exists := clash["hop-interval"]; exists && raw != nil {
		if interval, ok := durationValue(raw); ok {
			ob["hop_interval"] = interval
		}
	}
	if network := clashStr(clash, "network"); network == "tcp" || network == "udp" {
		ob["network"] = network
	}

	// OBFS — clash: obfs (type string) + obfs-password; singbox: obfs object
	if obfsType := clashStr(clash, "obfs"); obfsType != "" {
		if obfsType != "salamander" && obfsType != "gecko" {
			return nil
		}
		obfsPass := clashStr(clash, "obfs-password")
		if obfsPass == "" {
			return nil
		}
		obfsObj := map[string]any{"type": obfsType, "password": obfsPass}
		if obfsType == "gecko" {
			minSize := clashInt(clash, "obfs-min-packet-size")
			maxSize := clashInt(clash, "obfs-max-packet-size")
			if minSize > 0 && maxSize > 0 && minSize > maxSize {
				return nil
			}
			if minSize > 0 {
				obfsObj["min_packet_size"] = minSize
			}
			if maxSize > 0 {
				obfsObj["max_packet_size"] = maxSize
			}
		}
		ob["obfs"] = obfsObj
	}

	if up, ok := clashMbps(clash, "up"); ok {
		upMbps, roundedOK := roundedMbps(up)
		if !roundedOK {
			return nil
		}
		ob["up_mbps"] = upMbps
	}
	if down, ok := clashMbps(clash, "down"); ok {
		downMbps, roundedOK := roundedMbps(down)
		if !roundedOK {
			return nil
		}
		ob["down_mbps"] = downMbps
	}

	// Port hopping is optional; keep the validated server_port if parsing fails.
	// Replace it only after the complete ports expression has been validated.
	if ports := clashStr(clash, "ports"); ports != "" {
		if parsed, ok := sbServerPorts(ports); ok {
			ob["server_ports"] = parsed
			delete(ob, "server_port")
		}
	}

	// TLS (Hysteria2 always uses TLS)
	ob["tls"] = sbTLSAlways(clash, "sni")

	return ob
}
