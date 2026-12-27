package links

import (
	"encoding/base64"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// emitHysteria generates a hysteria:// link (Hysteria V1).
func emitHysteria(clash map[string]any, name string) (string, bool) {
	if realityOptsPresent(clash) { // R19
		return "", false
	}
	server := lStr(clash, "server")
	port := lInt(clash, "port")
	if server == "" || port == 0 {
		return "", false
	}
	authority, ok := hostPort(server, port)
	if !ok {
		return "", false
	}

	q := url.Values{}
	// A hysteria:// link carries auth as a query string, so the
	// credential must be printable text. An auth that decodes to
	// non-UTF-8 or non-printable bytes, or a non-printable auth-str,
	// cannot be represented: reject the node instead of silently
	// emitting a link with no (or mangled) credentials (b11e-01).
	authStr, _ := clash["auth-str"].(string)
	isPrintable := func(s string) bool {
		return utf8.ValidString(s) &&
			strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
	}
	if !isPrintable(authStr) {
		return "", false
	}
	if auth, _ := clash["auth"].(string); auth != "" {
		var decodedAuth string
		for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
			decoded, err := encoding.DecodeString(auth)
			if text := string(decoded); err == nil && text != "" && isPrintable(text) {
				decodedAuth = text
				break
			}
		}
		if decodedAuth == "" {
			return "", false
		}
		if authStr == "" {
			authStr = decodedAuth
		}
	}
	if authStr != "" {
		q.Set("auth", authStr)
	}
	for field, param := range map[string]string{"up": "upmbps", "down": "downmbps"} {
		value, ok := clash[field]
		if !ok || value == nil {
			return "", false
		}
		raw := strings.TrimSpace(fmt.Sprint(value))
		n, ok := parseLinkMbps(raw)
		if !ok {
			return "", false
		}
		bandwidth := strconv.FormatFloat(n, 'f', -1, 64)
		q.Set(param, bandwidth)
	}
	if sni := lSNI(clash, "sni"); sni != "" {
		q.Set("peer", sni)
	}
	if lBool(clash, "skip-cert-verify") {
		q.Set("insecure", "1")
	}
	if obfs := lStr(clash, "obfs"); obfs != "" {
		q.Set("obfs", "xplus")
		q.Set("obfsParam", obfs)
	}
	if alpn := lStringSlice(clash, "alpn"); len(alpn) > 0 {
		q.Set("alpn", strings.Join(alpn, ","))
	}
	if protocol := lStr(clash, "protocol"); protocol != "" && protocol != "udp" {
		q.Set("protocol", protocol)
	}
	if ports := lStr(clash, "ports"); ports != "" {
		q.Set("mport", ports)
	}

	link := fmt.Sprintf("hysteria://%s?%s#%s",
		authority,
		q.Encode(),
		fragment(name),
	)
	return link, true
}

// emitHysteria2 generates a hy2:// link.
// v2rayn preference → uses mport= param; subconverter preference → uses ports= param.
func emitHysteria2(clash map[string]any, name, pref string) (string, bool) {
	if realityOptsPresent(clash) { // R19
		return "", false
	}
	server := lStr(clash, "server")
	port := lInt(clash, "port")
	password := lStr(clash, "password")
	// Hysteria2 has no anonymous mode: a link without a password
	// cannot authenticate, so reject instead of emitting hy2://@...
	// (B08-1).
	if server == "" || port == 0 || password == "" {
		return "", false
	}
	authority, ok := hostPort(server, port)
	if !ok {
		return "", false
	}
	if obfs := lStr(clash, "obfs"); obfs != "" {
		if lStr(clash, "obfs-password") == "" || (obfs != "salamander" && obfs != "gecko") {
			return "", false
		}
	}

	q := url.Values{}
	setTLSClientParams(q, clash)
	if fingerprint := lStr(clash, "fingerprint"); fingerprint != "" {
		q.Set("pinSHA256", fingerprint)
	}
	if sni := lSNI(clash, "sni"); sni != "" {
		q.Set("sni", sni)
	}
	if lBool(clash, "skip-cert-verify") {
		q.Set("insecure", "1")
	}
	if obfs := lStr(clash, "obfs"); obfs != "" {
		q.Set("obfs", obfs)
	}
	if obfsPass := lStr(clash, "obfs-password"); obfsPass != "" {
		q.Set("obfs-password", obfsPass)
	}
	for _, field := range []string{"up", "down"} {
		switch value := clash[field].(type) {
		case string, int, int64, float64:
			n, ok := parseLinkMbps(fmt.Sprint(value))
			if !ok {
				// B-10: reject invalid bandwidths rather than emit an unusable hy2 link.
				return "", false
			}
			q.Set(field, strconv.FormatFloat(n, 'f', -1, 64))
		}
	}
	if ports := lStr(clash, "ports"); ports != "" {
		if pref == prefSubconverter {
			q.Set("ports", ports)
		} else {
			q.Set("mport", ports) // v2rayN uses mport
		}
	}

	userinfo := url.User(password).String()
	link := fmt.Sprintf("hy2://%s@%s?%s#%s",
		userinfo,
		authority,
		q.Encode(),
		fragment(name),
	)
	return link, true
}

// emitTUIC generates a tuic:// link (V5 only).
func emitTUIC(clash map[string]any, name string) (string, bool) {
	if realityOptsPresent(clash) { // R19
		return "", false
	}
	server := lStr(clash, "server")
	port := lInt(clash, "port")
	uuid := lStr(clash, "uuid")
	password := lStr(clash, "password")
	// TUIC requires both a UUID and a password; a malformed UUID
	// cannot authenticate either (B08-2).
	if server == "" || port == 0 || password == "" || !validTUICUUID(uuid) {
		return "", false
	}
	authority, ok := hostPort(server, port)
	if !ok {
		return "", false
	}

	q := url.Values{}
	setTLSClientParams(q, clash)
	if lBool(clash, "disable-sni") {
		q.Set("disable_sni", "1")
	} else if sni := lSNI(clash, "sni"); sni != "" {
		q.Set("sni", sni)
	}
	if lBool(clash, "skip-cert-verify") {
		q.Set("insecure", "1")
	}
	if lBool(clash, "reduce-rtt") {
		q.Set("reduce_rtt", "1")
	}
	if interval, ok := clash["heartbeat-interval"]; ok && interval != nil {
		if value := fmt.Sprint(interval); value != "" {
			q.Set("heartbeat_interval", value)
		}
	}
	if cc := lStr(clash, "congestion-controller"); cc != "" {
		q.Set("congestion_control", cc)
	}
	if udpMode := lStr(clash, "udp-relay-mode"); udpMode != "" {
		q.Set("udp_relay_mode", udpMode)
	}

	// uuid:password in userinfo
	userinfo := url.UserPassword(uuid, password).String()
	link := fmt.Sprintf("tuic://%s@%s?%s#%s",
		userinfo,
		authority,
		q.Encode(),
		fragment(name),
	)
	return link, true
}

// validTUICUUID reports whether s is a canonical 8-4-4-4-12 UUID.
func validTUICUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}

// emitWireGuard generates a wg:// link.
func emitWireGuard(clash map[string]any, name string) (string, bool) {
	server := lStr(clash, "server")
	port := lInt(clash, "port")
	privateKey := lStr(clash, "private-key")
	publicKey := lStr(clash, "public-key")
	if server == "" || port == 0 || privateKey == "" || publicKey == "" {
		return "", false
	}
	authority, ok := hostPort(server, port)
	if !ok {
		return "", false
	}

	q := url.Values{}
	q.Set("publickey", publicKey)
	if psk := lStr(clash, "pre-shared-key"); psk != "" {
		q.Set("presharedkey", psk)
	}
	for field, param := range map[string]string{
		"allowed-ips": "allowedips",
		"dns":         "dns",
	} {
		value := lStr(clash, field)
		if value == "" {
			value = strings.Join(lStringSlice(clash, field), ",")
		}
		if value != "" {
			q.Set(param, value)
		}
	}

	// address (ip/ipv6)
	addresses := []string{}
	if ip := lStr(clash, "ip"); ip != "" {
		addresses = append(addresses, ip)
	}
	if ipv6 := lStr(clash, "ipv6"); ipv6 != "" {
		addresses = append(addresses, ipv6)
	}
	if len(addresses) > 0 {
		q.Set("address", strings.Join(addresses, ","))
	}

	if mtu := lInt(clash, "mtu"); mtu > 0 {
		q.Set("mtu", fmt.Sprintf("%d", mtu))
	}

	// reserved: []uint8 or []any or string
	if rv := clash["reserved"]; rv != nil {
		switch v := rv.(type) {
		case []uint8:
			if len(v) != 3 {
				return "", false
			}
			parts := make([]string, len(v))
			for i, b := range v {
				parts[i] = fmt.Sprintf("%d", b)
			}
			q.Set("reserved", strings.Join(parts, ","))
		case []any:
			if len(v) != 3 {
				return "", false
			}
			parts := make([]string, 0, len(v))
			for _, item := range v {
				n, ok := reservedByte(item)
				if !ok {
					return "", false
				}
				parts = append(parts, strconv.Itoa(n))
			}
			q.Set("reserved", strings.Join(parts, ","))
		case string:
			if v != "" {
				parts := strings.Split(v, ",")
				if len(parts) != 3 {
					return "", false
				}
				normalized := make([]string, 0, len(parts))
				for _, part := range parts {
					n, ok := reservedByte(strings.TrimSpace(part))
					if !ok {
						return "", false
					}
					normalized = append(normalized, strconv.Itoa(n))
				}
				q.Set("reserved", strings.Join(normalized, ","))
			}
		default:
			return "", false
		}
	}

	link := fmt.Sprintf("wg://%s@%s?%s#%s",
		url.User(privateKey).String(),
		authority,
		q.Encode(),
		fragment(name),
	)
	return link, true
}

func parseLinkMbps(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	numericEnd := 0
	for i := 1; i <= len(s); i++ {
		if _, err := strconv.ParseFloat(strings.TrimSpace(s[:i]), 64); err == nil {
			numericEnd = i
		}
	}
	if numericEnd == 0 {
		return 0, false
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(s[:numericEnd]), 64)
	if err != nil || value <= 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	unit := strings.TrimSpace(s[numericEnd:])
	if unit == "" {
		return value, true
	}
	byteUnit := strings.HasSuffix(unit, "Bps")
	lower := strings.ToLower(unit)
	lower = strings.TrimSuffix(lower, "bps")
	multiplier := 0.0
	switch lower {
	case "":
		multiplier = 1
	case "k":
		multiplier = 1e3
	case "m":
		multiplier = 1e6
	case "g":
		multiplier = 1e9
	case "t":
		multiplier = 1e12
	default:
		return 0, false
	}
	if byteUnit {
		multiplier *= 8
	}
	value = value * multiplier / 1e6
	return value, value > 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func reservedByte(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		if v >= 0 && v <= 255 {
			return v, true
		}
	case int64:
		if v >= 0 && v <= 255 {
			return int(v), true
		}
	case float64:
		if v >= 0 && v <= 255 && math.Trunc(v) == v {
			return int(v), true
		}
	case string:
		n, err := strconv.Atoi(v)
		if err == nil && n >= 0 && n <= 255 {
			return n, true
		}
	}
	return 0, false
}

// trimMbps strips " Mbps" or "Mbps" suffix from a bandwidth string.
func trimMbps(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.ToLower(s), " mbps")
	s = strings.TrimSuffix(s, "mbps")
	return strings.TrimSpace(s)
}
