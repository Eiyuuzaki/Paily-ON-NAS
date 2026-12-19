package singbox

// toSingboxVLESS converts a clash VLESS proxy map to a sing-box vless outbound.
// Only fields that have a sing-box equivalent are emitted.
func toSingboxVLESS(clash map[string]any, tag string) map[string]any {
	if !outboundUsable(clash) || !validUUID(clashStr(clash, "uuid")) || !realityUsable(clash) {
		return nil
	}
	tls := sbTLS(clash, "servername")
	trans, ok := sbTransport(clash, tls != nil)
	flow := clashStr(clash, "flow")
	if !ok || (flow != "" && flow != "xtls-rprx-vision") || (flow == "xtls-rprx-vision" && trans != nil) {
		return nil
	}
	ob := map[string]any{
		"type":        "vless",
		"tag":         tag,
		"server":      clashStr(clash, "server"),
		"server_port": clashInt(clash, "port"),
		"uuid":        clashStr(clash, "uuid"),
	}

	if flow != "" {
		ob["flow"] = flow
	}
	if pe := clashStr(clash, "packet-encoding"); pe != "" {
		ob["packet_encoding"] = pe
	}

	// TLS (VLESS uses "servername" for SNI in clash)
	if tls != nil {
		ob["tls"] = tls
	}

	if mux := sbMultiplex(clash); mux != nil {
		ob["multiplex"] = mux
	}

	// Transport
	if trans != nil {
		ob["transport"] = trans
	}

	return ob
}
