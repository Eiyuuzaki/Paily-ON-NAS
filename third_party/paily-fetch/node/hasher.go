package node

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Hash returns a stable, content-based identifier for a proxy node.
//
// The hash encodes the tuple (type, server, port, auth-credential) where
// auth-credential is the primary secret field for the protocol:
//   - vmess / vless       → uuid
//   - trojan / anytls / hysteria2 / tuic (password variant) → password
//   - hysteria             → auth-str, decoded auth, raw auth, or password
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
	ptype = NormalizeProtocol(ptype)
	server := normalizeIdentityServer(clashString(clash, "server"))
	port := ClashPort(clash)
	if ptype == "" || server == "" || port == 0 {
		return ""
	}

	network := strings.ToLower(strings.TrimSpace(clashString(clash, "network")))
	if network == "" {
		network = "tcp"
	}
	rawSec := strings.ToLower(strings.TrimSpace(clashString(clash, "security")))
	security := ""
	if v, ok := clash["tls"].(bool); ok {
		// tls bool takes precedence over the security string (R14/C-06).
		if v {
			security = "tls"
		}
	} else {
		switch rawSec {
		case "", "false", "auto", "none":
			security = ""
		case "true", "tls":
			security = "tls"
		case "reality":
			security = "tls"
		default:
			if ptype != "vmess" {
				security = rawSec
			}
		}
	}
	// Reality builds a TLS layer downstream even when tls is false or omitted,
	// so it pins the transport security (R16/C-04).
	if rawSec == "reality" || hasRealityOpts(clash) {
		security = "tls"
	}
	ws, _ := clash["ws-opts"].(map[string]any)
	reality, _ := clash["reality-opts"].(map[string]any)
	grpc, _ := clash["grpc-opts"].(map[string]any)
	xhttp, _ := clash["xhttp-opts"].(map[string]any)
	h2, _ := clash["h2-opts"].(map[string]any)
	http, _ := clash["http-opts"].(map[string]any)
	// Default-valued protocol fields normalize to empty so a feed that
	// spells the default out dedupes with one that omits it.
	cipher := strings.ToLower(strings.TrimSpace(clashString(clash, "cipher")))
	if ptype == "vmess" && cipher == "auto" {
		cipher = ""
	}
	// vmess-security is vmess-only and must not duplicate raw security for
	// other protocols (R14/C-06).
	vmessSecurity := ""
	// Transport-security spellings are already normalized into the
	// security part above; copying them raw here would re-split
	// equivalent vmess nodes (R14 cross-review).
	// "none" is not excluded: for vmess it is the explicit no-encryption
	// cipher, distinct from the auto default (R14; R18 C-2 reverted).
	if ptype == "vmess" && rawSec != "auto" && rawSec != "true" && rawSec != "false" && rawSec != "tls" && rawSec != "reality" {
		vmessSecurity = rawSec
	}
	alterID := clashScalar(clash, "alterId")
	if alterID == "0" {
		alterID = ""
	}
	encryption := strings.ToLower(strings.TrimSpace(clashString(clash, "encryption")))
	if encryption == "none" {
		encryption = ""
	}
	echPart := ""
	if ech, ok := ExplicitECH(clash); ok {
		digest := ""
		// Disabled ECH has no config identity (R16/C-03).
		if ech.Enabled && len(ech.Config) > 0 {
			sum := sha256.Sum256(ech.Config)
			digest = hex.EncodeToString(sum[:])
		}
		echPart = strconv.FormatBool(ech.Enabled) + ":" + digest
	} else if rawSec != "reality" && !hasRealityOpts(clash) &&
		(clash["ech"] != nil || clash["ech-opts"] != nil) {
		// Malformed or empty explicit ECH still blocks distribution's
		// ECH-proof attachment, unlike an absent key (R15/C-04).
		echPart = "present"
	}
	parts := []string{
		"type:" + ptype,
		"server:" + hashIdentityServer(server),
		"port:" + strconv.Itoa(port),
		"auth:" + authIdentity(ptype, clash),
		"network:" + network,
		"security:" + security,
		"ws-path:" + clashString(ws, "path"),
		"ws-host:" + headerHost(ws["headers"]),
		"sni:" + strings.ToLower(strings.TrimSpace(clashString(clash, "sni"))),
		"servername:" + strings.ToLower(strings.TrimSpace(clashString(clash, "servername"))),
		"reality-public-key:" + clashString(reality, "public-key"),
		"reality-short-id:" + strings.ToLower(strings.TrimSpace(clashString(reality, "short-id"))),
		"ech:" + echPart,
		"flow:" + clashString(clash, "flow"),
		"grpc-service-name:" + clashString(grpc, "grpc-service-name"),
		"xhttp-path:" + clashString(xhttp, "path"),
		"xhttp-host:" + joinedHostList(xhttp["host"]),
		"h2-path:" + clashString(h2, "path"),
		"h2-host:" + joinedHostList(h2["host"]),
		"http-path:" + joinedStringList(http["path"]),
		"http-host:" + headerHostList(http["headers"]),
		"http-method:" + strings.ToUpper(clashString(http, "method")),
		"cipher:" + cipher,
		"protocol:" + clashString(clash, "protocol"),
		"protocol-param:" + clashString(clash, "protocol-param"),
		"obfs:" + clashString(clash, "obfs"),
		"obfs-param:" + clashString(clash, "obfs-param"),
		"obfs-password:" + NormalizeCredential(credentialString(clash, "obfs-password")),
		"vmess-security:" + vmessSecurity,
		"alter-id:" + alterID,
		"vless-encryption:" + encryption,
		"wireguard-public-key:" + clashString(clash, "public-key"),
	}
	// Length-prefix every part: bare separators let a value containing the
	// separator shift field boundaries and alias another node (R13/C-05).
	var cb strings.Builder
	for _, part := range parts {
		cb.WriteString(strconv.Itoa(len(part)))
		cb.WriteByte(':')
		cb.WriteString(part)
	}
	canonical := cb.String()
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:16])
}

// identityCanonicalKeys maps lower-cased top-level keys to their canonical
// spelling.
var identityCanonicalKeys = map[string]string{
	"server": "server", "type": "type", "port": "port", "name": "name",
	"uuid": "uuid", "password": "password", "username": "username",
	"private-key": "private-key", "key": "key", "psk": "psk",
	"cipher": "cipher", "alterid": "alterId", "protocol": "protocol",
	"protocol-param": "protocol-param", "obfs": "obfs",
	"obfs-param": "obfs-param", "obfs-password": "obfs-password",
	"encryption": "encryption", "public-key": "public-key",
	"sni": "sni", "servername": "servername", "network": "network",
	"security": "security", "flow": "flow", "tls": "tls",
	"auth": "auth", "auth-str": "auth-str",
	"private-key-passphrase": "private-key-passphrase",
	"host-key":               "host-key",
	"ech":                    "ech",
}

// identityOptsCanonicalKeys maps lower-cased transport option keys to their
// canonical spelling (R14/C-07). Canonical forms are all lowercase.
var identityOptsCanonicalKeys = map[string]string{
	"path":                   "path",
	"headers":                "headers",
	"host":                   "host",
	"method":                 "method",
	"enable":                 "enable",
	"config":                 "config",
	"public-key":             "public-key",
	"short-id":               "short-id",
	"grpc-service-name":      "grpc-service-name",
	"max-early-data":         "max-early-data",
	"early-data-header-name": "early-data-header-name",
	"v2ray-http-upgrade":     "v2ray-http-upgrade",
}

// identityCanonicalKey resolves both known identity keys and any *-opts key
// (R14/C-07).
func identityCanonicalKey(lower string) (string, bool) {
	if canonical, ok := identityCanonicalKeys[lower]; ok {
		return canonical, true
	}
	if strings.HasSuffix(lower, "-opts") {
		return lower, true
	}
	return "", false
}

func identityOptsCanonicalKey(lower string) (string, bool) {
	canonical, ok := identityOptsCanonicalKeys[lower]
	return canonical, ok
}

// foldIdentityKeys folds case-variant aliases against resolve, keeping an
// existing canonical key and resolving multiple aliases by sorted key.
func foldIdentityKeys(fields map[string]any, resolve func(string) (string, bool)) bool {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	changed := false
	for _, k := range keys {
		canonical, known := resolve(strings.ToLower(k))
		if !known || k == canonical {
			continue
		}
		if _, exists := fields[canonical]; !exists {
			fields[canonical] = fields[k]
		}
		delete(fields, k)
		changed = true
	}
	return changed
}

// NormalizeIdentityKeys removes case-variant aliases of identity keys
// (R13/C-02, R14/C-07): a feed carrying both "server" and "Server" must not
// let a case-insensitive downstream decoder pick the alias the guards never
// judged. An alias beside the canonical key is dropped; an alias alone is
// renamed. Multiple aliases resolve deterministically by sorted key.
// Returns whether the map changed.
func NormalizeIdentityKeys(fields map[string]any) bool {
	changed := foldIdentityKeys(fields, identityCanonicalKey)
	for k, v := range fields {
		if !strings.HasSuffix(strings.ToLower(k), "-opts") {
			continue
		}
		opts, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if foldIdentityKeys(opts, identityOptsCanonicalKey) {
			changed = true
		}
	}
	return changed
}

// NormalizeProtocol folds protocol spelling aliases to the canonical type
// used for identity and storage (hy2 -> hysteria2, socks -> socks5).
func NormalizeProtocol(raw string) string {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "hy2":
		return "hysteria2"
	case "socks":
		return "socks5"
	}
	return p
}

// SupportedProtocol reports whether a normalized protocol may enter the
// node pool. Built-in outbound types (direct/reject/pass/dns/...) are not
// proxies: a feed publishing them would leak or black-hole subscriber
// traffic once distributed (R13/C-01). Ingest rejects them and the hash
// backfill archives pre-existing rows.
func SupportedProtocol(ptype string) bool {
	switch ptype {
	case "vmess", "vless", "trojan", "ss", "ssr",
		"hysteria", "hysteria2", "tuic", "anytls",
		"wireguard", "socks5", "http",
		"mieru", "sudoku", "snell", "ssh", "naive", "masque":
		return true
	}
	return false
}

func clashString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func clashScalar(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return scalarStringValue(m[key])
}

func scalarStringValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case uint:
		return strconv.FormatUint(uint64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case uint32:
		return strconv.FormatUint(uint64(x), 10)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func headerHost(headers any) string {
	return headerHostList(headers)
}

func headerHostList(headers any) string {
	// Normalize the three header map shapes to one, then pick the Host
	// value deterministically: exact "Host", then "host", then the
	// lexicographically first case variant. Map iteration order must never
	// decide identity.
	normalized := make(map[string]any)
	switch h := headers.(type) {
	case map[string]any:
		normalized = h
	case map[string]string:
		for k, v := range h {
			normalized[k] = v
		}
	case map[string][]string:
		for k, v := range h {
			normalized[k] = v
		}
	default:
		return ""
	}
	for _, key := range []string{"Host", "host"} {
		if value, ok := normalized[key]; ok {
			if host := joinedHostList(value); host != "" {
				return host
			}
		}
	}
	keys := make([]string, 0, len(normalized))
	for key := range normalized {
		if strings.EqualFold(key, "host") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		if host := joinedHostList(normalized[key]); host != "" {
			return host
		}
	}
	return ""
}

func stringListValue(v any) []string {
	switch list := v.(type) {
	case string:
		if strings.TrimSpace(list) == "" {
			return nil
		}
		return []string{list}
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func joinedStringList(v any) string {
	return encodeStringList(stringListValue(v))
}

// encodeStringList length-prefixes elements so ["/a", "/b"] cannot alias
// the single string "/a,/b".
func encodeStringList(list []string) string {
	var b strings.Builder
	b.WriteString(strconv.Itoa(len(list)))
	for _, item := range list {
		b.WriteByte(':')
		b.WriteString(strconv.Itoa(len(item)))
		b.WriteByte(':')
		b.WriteString(item)
	}
	return b.String()
}

func joinedHostList(v any) string {
	raw := stringListValue(v)
	hosts := make([]string, 0, len(raw))
	for _, item := range raw {
		host := strings.ToLower(strings.TrimSpace(item))
		if host != "" {
			hosts = append(hosts, host)
		}
	}
	if len(hosts) == 0 {
		// Empty host lists must be indistinguishable from missing Host so
		// headerHostList keeps looking for a case-variant Host (R14/C-05).
		return ""
	}
	sort.Strings(hosts)
	return encodeStringList(hosts)
}

func authIdentity(ptype string, clash map[string]any) string {
	switch ptype {
	case "socks5", "http", "mieru", "naive":
		return encodeAuthParts(
			NormalizeCredential(credentialString(clash, "username")),
			NormalizeCredential(credentialString(clash, "password")),
		)
	case "ssh":
		return encodeAuthParts(
			NormalizeCredential(credentialString(clash, "username")),
			NormalizeCredential(credentialString(clash, "password")),
			NormalizeCredential(credentialString(clash, "private-key")),
			NormalizeCredential(credentialString(clash, "private-key-passphrase")),
			NormalizeCredential(credentialString(clash, "host-key")),
		)
	case "tuic":
		uuid := credentialString(clash, "uuid")
		pass := credentialString(clash, "password")
		if uuid != "" {
			return encodeAuthParts(
				NormalizeCredential(uuid),
				NormalizeCredential(pass),
			)
		}
		return "pass:" + NormalizeCredential(pass)
	default:
		return "secret:" + NormalizeCredential(AuthField(ptype, clash))
	}
}

func credentialString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return scalarStringValue(m[key])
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
	server = strings.TrimSpace(server)
	if strings.HasPrefix(server, "[") && strings.HasSuffix(server, "]") {
		server = strings.TrimSuffix(strings.TrimPrefix(server, "["), "]")
	}
	// The IPv6 zone is an interface name and can be case-sensitive;
	// only the address/host part is case-folded.
	zone, address := "", server
	if i := strings.LastIndex(server, "%"); i >= 0 {
		address, zone = server[:i], server[i:]
	}
	address = strings.TrimSuffix(strings.ToLower(address), ".")
	if ip := net.ParseIP(address); ip != nil {
		return ip.String() + zone
	}
	return address + zone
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
		s := credentialString(clash, "uuid")
		return s
	case "trojan", "anytls", "hysteria2":
		s := credentialString(clash, "password")
		return s
	case "hysteria":
		if authStr := credentialString(clash, "auth-str"); authStr != "" {
			return authStr
		}
		if auth := credentialString(clash, "auth"); auth != "" {
			for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
				if decoded, err := encoding.DecodeString(auth); err == nil && len(decoded) > 0 {
					return string(decoded)
				}
			}
			return auth
		}
		return credentialString(clash, "password")
	case "tuic":
		// TUIC V5 uses uuid; V4 uses only password
		if uuid := credentialString(clash, "uuid"); uuid != "" {
			s := credentialString(clash, "password")
			return uuid + ":" + s
		}
		s := credentialString(clash, "password")
		return s
	case "ss", "ssr":
		s := credentialString(clash, "password")
		return s
	case "wireguard":
		s := credentialString(clash, "private-key")
		return s
	case "socks5", "http":
		user := credentialString(clash, "username")
		pass := credentialString(clash, "password")
		return user + ":" + pass
	case "mieru":
		user := credentialString(clash, "username")
		pass := credentialString(clash, "password")
		return user + ":" + pass
	case "sudoku":
		s := credentialString(clash, "key")
		return s
	case "snell":
		s := credentialString(clash, "psk")
		return s
	case "ssh":
		return encodeAuthParts(
			credentialString(clash, "username"),
			credentialString(clash, "password"),
			credentialString(clash, "private-key"),
			credentialString(clash, "private-key-passphrase"),
			credentialString(clash, "host-key"),
		)
	case "naive":
		return encodeAuthParts(
			credentialString(clash, "username"),
			credentialString(clash, "password"),
		)
	case "masque":
		return credentialString(clash, "private-key")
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

func encodeAuthParts(parts ...string) string {
	var encoded strings.Builder
	for _, part := range parts {
		encoded.WriteString(strconv.Itoa(len(part)) + ":" + part)
	}
	return encoded.String()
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
