package singbox

// toSingboxVLESS converts a clash VLESS proxy map to a sing-box vless outbound.
// Only fields that have a sing-box equivalent are emitted.
func toSingboxVLESS(clash map[string]any, tag string) map[string]any {
	if !outboundUsable(clash) || !validUUID(clashStr(clash, "uuid")) || !realityUsable(clash) {
		return nil
	}
	if encryption := clashStr(clash, "encryption"); encryption != "" && encryption != "none" {
		return nil
	}
	packetEncoding := clashStr(clash, "packet-encoding")
	if packetEncoding != "" && packetEncoding != "none" && packetEncoding != "xudp" && packetEncoding != "packetaddr" {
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
	if packetEncoding != "" && packetEncoding != "none" {
		ob["packet_encoding"] = packetEncoding
	}
	if clashExplicitFalse(clash, "udp") {
		ob["network"] = "tcp"
	}
	mux, muxOK := sbMultiplex(clash)
	if !muxOK {
		return nil
	}
	if mux != nil {
		ob["multiplex"] = mux
	}

	// TLS (VLESS uses "servername" for SNI in clash)
	if tls != nil {
		ob["tls"] = tls
	}

	// Transport
	if trans != nil {
		ob["transport"] = trans
	}

	return ob
}
