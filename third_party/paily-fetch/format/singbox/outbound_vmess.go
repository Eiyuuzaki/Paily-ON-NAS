package singbox

// toSingboxVMess converts a clash VMess proxy map to a sing-box vmess outbound.
func toSingboxVMess(clash map[string]any, tag string) map[string]any {
	if !outboundUsable(clash) || !validUUID(clashStr(clash, "uuid")) || !realityUsable(clash) {
		return nil
	}
	cipher := clashStr(clash, "cipher")
	if cipher == "" {
		cipher = "auto"
	}
	if cipher != "auto" && cipher != "aes-128-gcm" && cipher != "chacha20-poly1305" && cipher != "none" && cipher != "zero" {
		return nil
	}
	packetEncoding := clashStr(clash, "packet-encoding")
	if packetEncoding != "" && packetEncoding != "none" && packetEncoding != "xudp" && packetEncoding != "packetaddr" {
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
	ob["security"] = cipher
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
