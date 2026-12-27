package links

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// emitVMess generates a vmess:// link.
// v2rayn preference → base64(JSON v=2 format)
// subconverter preference → same (subconverter also parses base64 JSON)
func emitVMess(clash map[string]any, name, _ string) (string, bool) {
	server, ok := validateServer(lStr(clash, "server"))
	port := lInt(clash, "port")
	uuid := lStr(clash, "uuid")
	if !ok || port < 1 || port > 65535 || uuid == "" {
		return "", false
	}

	obj := map[string]any{
		"v":    "2",
		"ps":   name,
		"add":  server,
		"port": port,
		"id":   uuid,
		"aid":  lInt(clash, "alterId"),
		"scy":  lStr(clash, "cipher"),
		"net":  lStr(clash, "network"),
	}
	if obj["net"] == "" {
		obj["net"] = "tcp"
	}
	if obj["scy"] == "" {
		obj["scy"] = "auto"
	}

	// TLS
	if lBool(clash, "tls") {
		obj["tls"] = "tls"
	} else {
		obj["tls"] = ""
	}
	if sni := lSNI(clash, "servername"); sni != "" {
		obj["sni"] = sni
	}
	clientParams := url.Values{}
	setTLSClientParams(clientParams, clash)
	for key, values := range clientParams {
		obj[key] = values[0]
	}
	if lBool(clash, "skip-cert-verify") {
		obj["insecure"] = 1
	}
	for field, param := range map[string]string{
		"spider-x":       "spx",
		"mldsa65-verify": "pqv",
		"cert-sha":       "pcs",
		"finalmask":      "fm",
	} {
		if value := lStr(clash, field); value != "" {
			obj[param] = value
		}
	}

	// Transport params
	network := lStr(clash, "network")
	if network == "" {
		network = "tcp"
	}
	switch network {
	case "ws", "httpupgrade":
		if raw, present := clash["ws-opts"]; present && raw != nil {
			if _, isMap := raw.(map[string]any); !isMap {
				return "", false
			}
		}
		if wsOpts := lMap(clash, "ws-opts"); wsOpts != nil {
			if raw, present := wsOpts["headers"]; present && raw != nil {
				if _, isMap := raw.(map[string]any); !isMap {
					return "", false
				}
			}
			if lHasUnrepresentableHeader(lMap(wsOpts, "headers")) {
				return "", false // R16 B-8: VMess links can carry only the Host header.
			}
			if upgrade, _ := wsOpts["v2ray-http-upgrade"].(bool); upgrade {
				obj["net"] = "httpupgrade"
			}
			if path := lStr(wsOpts, "path"); path != "" {
				obj["path"] = path
			}
			if hdrs := lMap(wsOpts, "headers"); hdrs != nil {
				host, ok := lHeaderHostSingle(hdrs)
				if !ok {
					return "", false
				}
				if host != "" {
					obj["host"] = host
				}
			}
		}
	case "http":
		httpOpts := lMap(clash, "http-opts")
		if method := lStr(httpOpts, "method"); method != "" && !strings.EqualFold(method, "GET") {
			return "", false // R16 B-9: VMess links' HTTP transport cannot represent a method.
		}
		if lHasUnrepresentableHeader(lMap(httpOpts, "headers")) {
			return "", false // R16 cross-review X-1: VMess HTTP links can carry only Host.
		}
		path, ok := lSingleString(httpOpts, "path")
		if !ok {
			return "", false
		}
		if path == "" {
			path = lStr(clash, "path")
		}
		if path != "" {
			obj["path"] = path
		}
		host, ok := lHeaderHostSingle(lMap(httpOpts, "headers"))
		if !ok {
			return "", false
		}
		if host == "" {
			host, ok = lSingleString(httpOpts, "host")
			if !ok {
				return "", false
			}
		}
		if host == "" {
			host = lStr(clash, "host")
		}
		if host != "" {
			obj["host"] = host
		}
	case "grpc":
		if grpcOpts := lMap(clash, "grpc-opts"); grpcOpts != nil {
			if mode := lStr(grpcOpts, "grpc-mode"); mode != "" && mode != "gun" {
				return "", false // R16 B-7: links cannot represent non-gun gRPC modes.
			}
			obj["path"] = lStr(grpcOpts, "grpc-service-name")
			if authority := lStr(grpcOpts, "grpc-authority"); authority != "" {
				obj["host"] = authority
			}
		}
	case "h2":
		if h2Opts := lMap(clash, "h2-opts"); h2Opts != nil {
			path, ok := lSingleString(h2Opts, "path")
			if !ok {
				return "", false
			}
			if path != "" {
				obj["path"] = path
			}
			host, ok := lSingleString(h2Opts, "host")
			if !ok {
				return "", false
			}
			if host != "" {
				obj["host"] = host
			}
		}
	case "xhttp":
		if xhttpOpts := lMap(clash, "xhttp-opts"); xhttpOpts != nil {
			if path := lStr(xhttpOpts, "path"); path != "" {
				obj["path"] = path
			}
			host, ok := lSingleString(xhttpOpts, "host")
			if !ok {
				return "", false
			}
			if host != "" {
				obj["host"] = host
			}
			if mode := lStr(xhttpOpts, "mode"); mode != "" {
				obj["mode"] = mode
			}
			if extra := lExtraString(xhttpOpts, "extra"); extra != "" {
				obj["extra"] = extra
			}
		}
	case "tcp":
		headerType, host, path, representable := lTCPParams(clash)
		if !representable {
			return "", false
		}
		if headerType != "" {
			obj["type"] = headerType
		}
		if host != "" {
			obj["host"] = host
		}
		if path != "" {
			obj["path"] = path
		}
	case "kcp":
		if headerType := lStr(clash, "header-type"); headerType != "" {
			obj["type"] = headerType
		}
		if seed := lStr(clash, "seed"); seed != "" {
			obj["path"] = seed
		}
	case "quic":
		if headerType := lStr(clash, "header-type"); headerType != "" {
			obj["type"] = headerType
		}
		if security := lStr(clash, "quic-security"); security != "" {
			obj["host"] = security
		}
		if key := lStr(clash, "key"); key != "" {
			obj["path"] = key
		}
	default:
		return "", false
	}

	// Reality opts: empty options are absent; non-empty Reality without a
	// public key cannot be expressed in a link, so drop the node (R18 B-1).
	if realityOptsMalformed(clash) { // R19
		return "", false
	}
	if ro := lMap(clash, "reality-opts"); len(ro) > 0 {
		pbk := lStr(ro, "public-key")
		if pbk == "" {
			return "", false
		}
		obj["tls"] = "reality"
		obj["pbk"] = pbk
		if raw, present := ro["short-id"]; present && raw != nil {
			sid, isStr := raw.(string)
			if !isStr {
				return "", false
			}
			if sid != "" {
				obj["sid"] = sid
			}
		}
	}

	j, err := json.Marshal(obj)
	if err != nil {
		return "", false
	}
	encoded := base64.StdEncoding.EncodeToString(j)
	return "vmess://" + encoded, true
}

// emitVLESS generates a vless:// link.
// It covers common VLESS fields but does not implement the complete RPRX link standard.
func emitVLESS(clash map[string]any, name string) (string, bool) {
	server := lStr(clash, "server")
	port := lInt(clash, "port")
	uuid := lStr(clash, "uuid")
	if server == "" || port == 0 || uuid == "" {
		return "", false
	}
	authority, ok := hostPort(server, port)
	if !ok {
		return "", false
	}

	if flow := lStr(clash, "flow"); flow != "" {
		if flow != "xtls-rprx-vision" {
			return "", false
		}
		if !lBool(clash, "tls") && lStr(lMap(clash, "reality-opts"), "public-key") == "" {
			return "", false
		}
	}

	q := url.Values{}
	if !setTLSParams(q, clash, "servername") {
		return "", false
	}
	if !setTransportParams(q, clash) {
		return "", false
	}
	if flow := lStr(clash, "flow"); flow != "" {
		q.Set("flow", flow)
	}
	if pe := lStr(clash, "packet-encoding"); pe != "" {
		q.Set("packet-encoding", pe)
	}
	if enc := lStr(clash, "encryption"); enc != "" {
		q.Set("encryption", enc)
	} else {
		q.Set("encryption", "none")
	}

	link := fmt.Sprintf("vless://%s@%s?%s#%s",
		url.User(uuid).String(),
		authority,
		q.Encode(),
		fragment(name),
	)
	return link, true
}

// emitTrojan generates a trojan:// link.
func emitTrojan(clash map[string]any, name string) (string, bool) {
	server := lStr(clash, "server")
	port := lInt(clash, "port")
	password := lStr(clash, "password")
	if server == "" || port == 0 || password == "" {
		return "", false
	}
	authority, ok := hostPort(server, port)
	if !ok {
		return "", false
	}

	q := url.Values{}
	if !setTLSParams(q, clash, "sni") {
		return "", false
	}
	if !setTransportParams(q, clash) {
		return "", false
	}
	if q.Get("security") == "" {
		q.Set("security", "tls")
	}

	link := fmt.Sprintf("trojan://%s@%s?%s#%s",
		url.User(password).String(),
		authority,
		q.Encode(),
		fragment(name),
	)
	return link, true
}
