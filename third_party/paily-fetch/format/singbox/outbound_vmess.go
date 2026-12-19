package singbox

// toSingboxVMess converts a clash VMess proxy map to a sing-box vmess outbound.
func toSingboxVMess(clash map[string]any, tag string) map[string]any {
	if !outboundUsable(clash) || !validUUID(clashStr(clash, "uuid")) || !realityUsable(clash) {
		return nil
	}
	tls := sbTLS(clash, "servername")
	trans, ok := sbTransport(clash, tls != nil)
	if !ok {
		return nil
	}
	ob := map[string]any{
		"type":        "vmess",
		"tag":         tag,
		"server":      clashStr(clash, "server"),
		"server_port": clashInt(clash, "port"),
		"uuid":        clashStr(clash, "uuid"),
	}

	// alterId
	if aid := clashInt(clash, "alterId"); aid > 0 {
		ob["alter_id"] = aid
	}

	// cipher → security
	if cipher := clashStr(clash, "cipher"); cipher != "" && cipher != "auto" {
		ob["security"] = cipher
	} else {
		ob["security"] = "auto"
	}

	// TLS (VMess uses "servername" for SNI in clash)
	if tls != nil {
		ob["tls"] = tls
	}

	// Transport
	if trans != nil {
		ob["transport"] = trans
	}

	return ob
}
