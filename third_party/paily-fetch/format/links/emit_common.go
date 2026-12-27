package links

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// ─── clash map helpers (duplicated from format/singbox for package isolation) ─

func lStr(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

// lSNI prefers primaryKey and falls back to its SNI alias.
func lSNI(clash map[string]any, primaryKey string) string {
	if sni := lStr(clash, primaryKey); sni != "" {
		return sni
	}
	if primaryKey == "servername" {
		return lStr(clash, "sni")
	}
	return lStr(clash, "servername")
}

func lInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case float64:
		if v != float64(int64(v)) {
			return 0
		}
		return int(v)
	case int64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}

func lBool(m map[string]any, key string) bool {
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1"
	}
	return false
}

func lStringSlice(m map[string]any, key string) []string {
	v, ok := m[key]
	if !ok {
		return nil
	}
	switch val := v.(type) {
	case []string:
		return val
	case []any:
		result := make([]string, 0, len(val))
		for _, item := range val {
			if s, ok2 := item.(string); ok2 {
				result = append(result, s)
			}
		}
		return result
	}
	return nil
}

func lMap(m map[string]any, key string) map[string]any {
	v, ok := m[key]
	if !ok {
		return nil
	}
	sub, _ := v.(map[string]any)
	return sub
}

// realityOptsPresent reports whether reality-opts is meaningfully present (R19).
func realityOptsPresent(clash map[string]any) bool {
	v, ok := clash["reality-opts"]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		return len(x) > 0
	case string:
		return strings.TrimSpace(x) != ""
	default:
		return true
	}
}

// realityOptsMalformed reports malformed reality-opts values (R19).
func realityOptsMalformed(clash map[string]any) bool {
	v, ok := clash["reality-opts"]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		return false
	case string:
		return strings.TrimSpace(x) != ""
	default:
		return true
	}
}

func lAnyString(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok {
		return ""
	}
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case []any:
		if len(val) == 0 {
			return ""
		}
		s, _ := val[0].(string)
		return s
	case []string:
		if len(val) == 0 {
			return ""
		}
		return val[0]
	}
	return ""
}

func lSingleString(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok {
		return "", true
	}
	switch val := v.(type) {
	case string:
		return val, true
	case []string:
		result := ""
		for _, s := range val {
			if s == "" {
				continue
			}
			if result != "" && result != s {
				return "", false
			}
			result = s
		}
		return result, true
	case []any:
		result := ""
		for _, item := range val {
			s, ok := item.(string)
			if !ok {
				return "", false
			}
			if s == "" {
				continue
			}
			if result != "" && result != s {
				return "", false
			}
			result = s
		}
		return result, true
	default:
		return "", false
	}
}

// lHeaderHost accepts string and list values and checks header names in a stable order.
func lHeaderHost(headers map[string]any) string {
	if host := lAnyString(headers, "Host"); host != "" {
		return host
	}

	keys := make([]string, 0, len(headers))
	for key := range headers {
		if key != "Host" && strings.EqualFold(key, "Host") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)

	for _, key := range keys {
		if host := lAnyString(headers, key); host != "" {
			return host
		}
	}
	return ""
}

func lHeaderHostSingle(headers map[string]any) (string, bool) {
	keys := make([]string, 0, len(headers))
	for key := range headers {
		if strings.EqualFold(key, "Host") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	host := ""
	for _, key := range keys {
		value, ok := lSingleString(headers, key)
		if !ok {
			return "", false
		}
		if value == "" {
			continue
		}
		if host != "" && host != value {
			return "", false
		}
		host = value
	}
	return host, true
}

// lHasUnrepresentableHeader detects non-Host headers that links cannot encode (R16 B-8).
func lHasUnrepresentableHeader(headers map[string]any) bool {
	for key, value := range headers {
		if strings.EqualFold(key, "Host") || value == nil {
			continue
		}
		switch val := value.(type) {
		case string:
			if val != "" {
				return true
			}
		case []string:
			for _, item := range val {
				if item != "" {
					return true
				}
			}
		case []any:
			for _, item := range val {
				if s, ok := item.(string); !ok || s != "" {
					return true
				}
			}
		default:
			return true
		}
	}
	return false
}

// lTCPParams shares TCP header precedence between URL queries and VMess JSON.
func lTCPParams(clash map[string]any) (headerType, host, path string, representable bool) {
	httpOpts := lMap(clash, "http-opts")
	headerType = lStr(clash, "header-type")
	// Options imply HTTP only when no explicit header type was supplied.
	if headerType == "" && httpOpts != nil {
		headerType = "http"
	}
	host = lStr(clash, "host")
	if headerType != "http" {
		return headerType, host, path, true
	}
	if lHasUnrepresentableHeader(lMap(httpOpts, "headers")) {
		return headerType, host, path, false // R16 cross-review X-1: HTTP camouflage links carry only Host.
	}
	if method := lStr(httpOpts, "method"); method != "" && method != "GET" {
		return headerType, host, path, false // R16 cross-review X-2: HTTP camouflage links cannot represent a method.
	}
	// HTTP headers win over legacy option fields; empty values fall back.
	headerHost, ok := lHeaderHostSingle(lMap(httpOpts, "headers"))
	if !ok {
		return headerType, host, path, false
	}
	optionPath, ok := lSingleString(httpOpts, "path")
	if !ok {
		return headerType, host, path, false
	}
	if h := headerHost; h != "" {
		host = h
	} else {
		optionHost, ok := lSingleString(httpOpts, "host")
		if !ok {
			return headerType, host, path, false
		}
		if optionHost != "" {
			host = optionHost
		}
	}
	path = optionPath
	if path == "" {
		path = lStr(clash, "path")
	}
	return headerType, host, path, true
}

func lExtraString(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	switch reflect.TypeOf(v).Kind() {
	case reflect.Map, reflect.Slice:
		b, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(b)
	default:
		return fmt.Sprint(v)
	}
}

// ─── URL construction helpers ─────────────────────────────────────────────────

// validateServer rejects authority delimiters and returns a bare host.
func validateServer(server string) (string, bool) {
	if strings.HasPrefix(server, "[") && strings.HasSuffix(server, "]") {
		server = server[1 : len(server)-1]
		if !strings.ContainsRune(server, ':') {
			return "", false
		}
	}
	if server == "" || strings.ContainsAny(server, `@/?#\[]%`) ||
		strings.IndexFunc(server, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", false
	}
	if strings.ContainsRune(server, ':') && net.ParseIP(server) == nil {
		return "", false
	}
	return server, true
}

// hostPort formats server:port, quoting IPv6 hosts.
func hostPort(server string, port int) (string, bool) {
	server, ok := validateServer(server)
	if !ok || port < 1 || port > 65535 {
		return "", false
	}
	return net.JoinHostPort(server, strconv.Itoa(port)), true
}

// setTLSClientParams appends fields shared by TLS-based protocols.
func setTLSClientParams(q url.Values, clash map[string]any) {
	if fp := lStr(clash, "client-fingerprint"); fp != "" {
		q.Set("fp", fp)
	}
	if alpn := lStringSlice(clash, "alpn"); len(alpn) > 0 {
		// url.Values.Encode escapes the value itself. Escaping here as well
		// shipped h2%252Chttp%252F1.1, which a reader decodes once into a list
		// no server offers.
		q.Set("alpn", strings.Join(alpn, ","))
	}
	if ech, ok := node.ExplicitECH(clash); ok && ech.Enabled && len(ech.Config) > 0 {
		q.Set("ech", base64.StdEncoding.EncodeToString(ech.Config))
	}
}

// setTLSParams appends TLS-related query params to q, returning false when
// Reality cannot be represented and the caller must drop the node (R18 B-1).
// sniKey is the clash field for SNI ("servername" for vmess/vless, "sni" otherwise).
func setTLSParams(q url.Values, clash map[string]any, sniKey string) bool {
	setTLSClientParams(q, clash)
	if lBool(clash, "tls") {
		q.Set("security", "tls")
	}
	if sni := lSNI(clash, sniKey); sni != "" {
		q.Set("sni", sni)
	}
	if lBool(clash, "skip-cert-verify") {
		q.Set("allowInsecure", "1")
	}
	if spx := lStr(clash, "spider-x"); spx != "" {
		q.Set("spx", spx)
	}
	if pqv := lStr(clash, "mldsa65-verify"); pqv != "" {
		q.Set("pqv", pqv)
	}
	if pcs := lStr(clash, "cert-sha"); pcs != "" {
		q.Set("pcs", pcs)
	}
	if fm := lStr(clash, "finalmask"); fm != "" {
		q.Set("fm", fm)
	}
	// Empty options are absent; non-empty Reality without a public key
	// cannot be expressed in a link, so drop the node instead of emitting
	// ordinary TLS parameters (R18 B-1).
	if realityOptsMalformed(clash) {
		return false
	}
	if ro := lMap(clash, "reality-opts"); len(ro) > 0 {
		pbk := lStr(ro, "public-key")
		if pbk == "" {
			return false
		}
		q.Set("security", "reality")
		q.Set("pbk", pbk)
		if raw, present := ro["short-id"]; present && raw != nil {
			sid, isStr := raw.(string)
			if !isStr {
				return false
			}
			if sid != "" {
				q.Set("sid", sid)
			}
		}
	}
	return true
}

// setTransportParams appends network/transport query params to q.
// It reports false for a network links cannot express, so the caller
// drops the node instead of emitting an unparseable type value.
func setTransportParams(q url.Values, clash map[string]any) bool {
	network := lStr(clash, "network")
	implicitTCP := network == ""
	if implicitTCP {
		// R16 B-6: empty network is TCP (as VMess treats it); the tcp
		// branch below must still see HTTP-camouflage params.
		network = "tcp"
	} else {
		q.Set("type", network)
	}

	switch network {
	case "ws":
		if wsOpts := lMap(clash, "ws-opts"); wsOpts != nil {
			if upgrade, _ := wsOpts["v2ray-http-upgrade"].(bool); upgrade {
				q.Set("type", "httpupgrade")
			}
			if path := lStr(wsOpts, "path"); path != "" {
				q.Set("path", path)
			}
			if hdrs := lMap(wsOpts, "headers"); hdrs != nil {
				if lHasUnrepresentableHeader(hdrs) {
					return false
				}
				host, ok := lHeaderHostSingle(hdrs)
				if !ok {
					return false
				}
				if host != "" {
					q.Set("host", host)
				}
			}
		}
	case "httpupgrade":
		// Native httpupgrade carries its path/Host in ws-opts, same as the
		// v2ray-http-upgrade flag on a ws node (sing-box reads it there too).
		if wsOpts := lMap(clash, "ws-opts"); wsOpts != nil {
			if path := lStr(wsOpts, "path"); path != "" {
				q.Set("path", path)
			}
			if hdrs := lMap(wsOpts, "headers"); hdrs != nil {
				if lHasUnrepresentableHeader(hdrs) {
					return false
				}
				host, ok := lHeaderHostSingle(hdrs)
				if !ok {
					return false
				}
				if host != "" {
					q.Set("host", host)
				}
			}
		}
	case "grpc":
		if grpcOpts := lMap(clash, "grpc-opts"); grpcOpts != nil {
			if svc := lStr(grpcOpts, "grpc-service-name"); svc != "" {
				q.Set("serviceName", svc)
			}
			if authority := lStr(grpcOpts, "grpc-authority"); authority != "" {
				q.Set("authority", authority)
			}
			if mode := lStr(grpcOpts, "grpc-mode"); mode != "" {
				q.Set("mode", mode)
			}
		}
	case "h2":
		if h2Opts := lMap(clash, "h2-opts"); h2Opts != nil {
			path, ok := lSingleString(h2Opts, "path")
			if !ok {
				return false
			}
			if path != "" {
				q.Set("path", path)
			}
			host, ok := lSingleString(h2Opts, "host")
			if !ok {
				return false
			}
			if host != "" {
				q.Set("host", host)
			}
		}
	case "xhttp":
		if xhttpOpts := lMap(clash, "xhttp-opts"); xhttpOpts != nil {
			if path := lStr(xhttpOpts, "path"); path != "" {
				q.Set("path", path)
			}
			host, ok := lSingleString(xhttpOpts, "host")
			if !ok {
				return false
			}
			if host != "" {
				q.Set("host", host)
			}
			if mode := lStr(xhttpOpts, "mode"); mode != "" {
				q.Set("mode", mode)
			}
			if extra := lExtraString(xhttpOpts, "extra"); extra != "" {
				q.Set("extra", extra)
			}
		}
	case "kcp":
		if seed := lStr(clash, "seed"); seed != "" {
			q.Set("seed", seed)
		}
		if headerType := lStr(clash, "header-type"); headerType != "" {
			q.Set("headerType", headerType)
		}
	case "quic":
		if headerType := lStr(clash, "header-type"); headerType != "" {
			q.Set("headerType", headerType)
		}
		if quicSecurity := lStr(clash, "quic-security"); quicSecurity != "" {
			q.Set("quicSecurity", quicSecurity)
		}
		if key := lStr(clash, "key"); key != "" {
			q.Set("key", key)
		}
	case "tcp":
		headerType, host, path, representable := lTCPParams(clash)
		if !representable {
			return false
		}
		if implicitTCP && (headerType != "" || host != "" || path != "") {
			// Only spell out type=tcp when camouflage params ride along;
			// plain nodes keep their previous byte-identical link.
			q.Set("type", "tcp")
		}
		if headerType != "" {
			q.Set("headerType", headerType)
		}
		if host != "" {
			q.Set("host", host)
		}
		if path != "" {
			q.Set("path", path)
		}
	case "http":
		httpOpts := lMap(clash, "http-opts")
		if method := lStr(httpOpts, "method"); method != "" && method != "GET" {
			return false // R16 B-9: links' HTTP transport cannot represent a method.
		}
		if lHasUnrepresentableHeader(lMap(httpOpts, "headers")) {
			return false // R16 cross-review X-1: links' HTTP transport can carry only Host.
		}
		headerHost, ok := lHeaderHostSingle(lMap(httpOpts, "headers"))
		if !ok {
			return false
		}
		path, ok := lSingleString(httpOpts, "path")
		if !ok {
			return false
		}
		if path == "" {
			path = lStr(clash, "path")
		}
		if path != "" {
			q.Set("path", path)
		}
		host := headerHost
		if host == "" {
			optionHost, ok := lSingleString(httpOpts, "host")
			if !ok {
				return false
			}
			host = optionHost
		}
		if host == "" {
			host = lStr(clash, "host")
		}
		if host != "" {
			q.Set("host", host)
		}
	default:
		return false
	}
	return true
}

// fragment returns the URL fragment encoding the node name.
func fragment(name string) string {
	return url.PathEscape(name)
}

// intToStr formats an int as decimal string or returns "" for 0.
func intToStr(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}
