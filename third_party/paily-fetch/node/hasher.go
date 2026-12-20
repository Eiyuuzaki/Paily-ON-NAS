package node

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Hash returns a stable, content-based identifier for a proxy node.
//
// The hash encodes the tuple (type, server, port, auth-credential) where
// auth-credential is the primary secret field for the protocol:
//   - vmess / vless       → uuid
//   - trojan / anytls / hysteria / hysteria2 / tuic (password variant) → password
//   - tuic (uuid variant) → uuid
//   - ss / ssr            → password
//   - wireguard           → private-key
//   - socks5 / http       → username:password
//   - mieru               → username:password
//   - sudoku              → key
//   - snell               → psk
//   - (other)             → empty string
//
// The digest is the first 16 hex bytes of SHA-256(canonical) — 32 hex chars.
// If the clash map is missing "type", "server", or "port" the function returns
// an empty string (rather than panicking) so callers can treat it as unknown.
func Hash(clash map[string]any) string {
	ptype, _ := clash["type"].(string)
	ptype = strings.ToLower(strings.TrimSpace(ptype))
	server := normalizeIdentityServer(clashString(clash, "server"))
	port := ClashPort(clash)
	if ptype == "" || server == "" || port == 0 {
		return ""
	}

	auth := NormalizeCredential(AuthField(ptype, clash))
	network := strings.ToLower(strings.TrimSpace(clashString(clash, "network")))
	if network == "" {
		network = "tcp"
	}
	security := ""
	if v, ok := clash["tls"].(bool); ok {
		security = strconv.FormatBool(v)
	} else {
		security = strings.ToLower(strings.TrimSpace(clashString(clash, "security")))
	}
	ws, _ := clash["ws-opts"].(map[string]any)
	reality, _ := clash["reality-opts"].(map[string]any)
	grpc, _ := clash["grpc-opts"].(map[string]any)
	sni := clashString(clash, "servername")
	if strings.TrimSpace(sni) == "" {
		sni = clashString(clash, "sni")
	}
	canonical := strings.Join([]string{
		ptype, hashIdentityServer(server), strconv.Itoa(port), auth,
		network, security, clashString(ws, "path"), strings.TrimSpace(sni),
		clashString(reality, "public-key"), clashString(clash, "flow"),
		clashString(grpc, "grpc-service-name"),
	}, "|")
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:16])
}

func clashString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// NormalizeIdentityServer is the exported storage-side form of
// normalizeIdentityServer, shared with internal/node ingest so storage and
// identity hashing can never drift apart.
func NormalizeIdentityServer(server string) string {
	return normalizeIdentityServer(server)
}

// HashIdentityServer is the exported form of hashIdentityServer for tests
// outside this package.
func HashIdentityServer(server string) string {
	return hashIdentityServer(server)
}

func normalizeIdentityServer(server string) string {
	server = strings.ToLower(strings.TrimSpace(server))
	server = strings.TrimSuffix(server, ".")
	if strings.HasPrefix(server, "[") && strings.HasSuffix(server, "]") {
		server = strings.TrimSuffix(strings.TrimPrefix(server, "["), "]")
	}
	zone, address := "", server
	if i := strings.LastIndex(server, "%"); i >= 0 {
		address, zone = server[:i], server[i:]
	}
	if ip := net.ParseIP(address); ip != nil {
		server = ip.String() + zone
	}
	return server
}

func hashIdentityServer(server string) string {
	const marker = "-g03."
	if i := strings.Index(server, marker); i > 0 {
		head := server[:i]
		if len(head) >= 6 && len(head) <= 8 && isLowerAlnum(head) {
			return server[i+1:]
		}
	}
	return server
}

func isLowerAlnum(s string) bool {
	for i := range s {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// AuthField returns the primary authentication credential for the given protocol.
func AuthField(ptype string, clash map[string]any) string {
	switch ptype {
	case "vmess", "vless":
		s, _ := clash["uuid"].(string)
		return s
	case "trojan", "anytls", "hysteria", "hysteria2":
		s, _ := clash["password"].(string)
		return s
	case "tuic":
		// TUIC V5 uses uuid; V4 uses only password
		if uuid, ok := clash["uuid"].(string); ok && uuid != "" {
			s, _ := clash["password"].(string)
			return uuid + ":" + s
		}
		s, _ := clash["password"].(string)
		return s
	case "ss", "ssr":
		s, _ := clash["password"].(string)
		return s
	case "wireguard":
		s, _ := clash["private-key"].(string)
		return s
	case "socks5", "http":
		user, _ := clash["username"].(string)
		pass, _ := clash["password"].(string)
		return user + ":" + pass
	case "mieru":
		user, _ := clash["username"].(string)
		pass, _ := clash["password"].(string)
		return user + ":" + pass
	case "sudoku":
		s, _ := clash["key"].(string)
		return s
	case "snell":
		s, _ := clash["psk"].(string)
		return s
	default:
		stable := make(map[string]any, len(clash))
		for k, v := range clash {
			switch strings.ToLower(k) {
			case "name", "server", "port", "type", "udp", "tfo", "skip-cert-verify",
				"client-fingerprint", "smux", "dialer-proxy", "interface-name",
				"ip-version", "test-url", "timeout":
				continue
			default:
				stable[k] = v
			}
		}
		b, _ := json.Marshal(stable)
		return string(b)
	}
}

// NormalizeCredential repeatedly percent-decodes a credential until it
// stabilises. Invalid escapes are preserved verbatim.
func NormalizeCredential(s string) string {
	for {
		decoded, err := url.PathUnescape(s)
		if err != nil || decoded == s {
			return s
		}
		s = decoded
	}
}

// ClashPort accepts only integral numeric values in the valid TCP/UDP port
// range. Numeric strings and fractional values are deliberately rejected.
func ClashPort(clash map[string]any) int {
	var p int
	switch v := clash["port"].(type) {
	case int:
		p = v
	case float64:
		p = int(v)
		if float64(p) != v {
			return 0
		}
	case int64:
		p = int(v)
	default:
		return 0
	}
	if p < 1 || p > 65535 {
		return 0
	}
	return p
}
