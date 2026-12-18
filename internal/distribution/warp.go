package distribution

import (
	"encoding/json"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// warpConfig is the persisted shape of the optional WARP (MASQUE/QUIC) exit.
//
// The exit is a standalone last-resort fallback, not a pool node: it never
// passes the checker and carries no score. Measured 2026-12-18 from this line:
// every endpoint (162.159.198.1/.2 and the 2606:4700:102::/128 pair) lands in
// LAX with a Cloudflare exit segment that consumer services already flag as
// VPN; the IPv6 pair fails the QUIC TLS handshake. MASQUE reaches blocked
// targets end-to-end where the former WireGuard line did not, so it replaces
// the WireGuard fallback. It is offered for reachability only, never as a
// replacement for a clean VPS or a CF Worker.
type warpConfig struct {
	Server     string `json:"server"`
	Port       int    `json:"port"`
	PrivateKey string `json:"private-key"`
	PublicKey  string `json:"public-key"`
	IP         string `json:"ip"`
	URI        string `json:"uri"`
	SNI        string `json:"sni"`
	Network    string `json:"network"`
	Congestion string `json:"congestion-controller"`
	IPStack    string `json:"ip-stack"`
	MTU        int    `json:"mtu"`
	Name       string `json:"name"`
	Region     string `json:"region"`
}

// validWARPEndpoint reports whether the stored config can produce a dialable
// MASQUE outbound. The private key is a base64-encoded EC DER blob from the
// WARP MASQUE registration; a 44-char WireGuard key decodes to a bare scalar
// and fails ASN.1 parsing. A half-written config would render a node the
// client cannot dial, which is worse than emitting nothing.
func validWARPEndpoint(c warpConfig) bool {
	return strings.TrimSpace(c.Server) != "" &&
		c.Port > 0 && c.Port <= 65535 &&
		strings.TrimSpace(c.PrivateKey) != "" &&
		strings.TrimSpace(c.PublicKey) != "" &&
		strings.TrimSpace(c.IP) != ""
}

// clashMap renders the config as a mihomo/clash MASQUE proxy entry.
//
// "ip" must carry the /32 prefix: mihomo's MASQUE adapter parses it as a
// prefixed address, unlike the WireGuard adapter that rejected the suffix.
func (c warpConfig) clashMap() map[string]any {
	m := map[string]any{
		"name":               c.Name,
		"type":               "masque",
		"server":             c.Server,
		"port":               c.Port,
		"private-key":        c.PrivateKey,
		"public-key":         c.PublicKey,
		"ip":                 c.IP,
		"network":            c.Network,
		"udp":                true,
		"remote-dns-resolve": true,
		"handshake-timeout":  5,
		"mtu":                c.MTU,
	}
	if c.URI != "" {
		m["uri"] = c.URI
	}
	if c.SNI != "" {
		m["sni"] = c.SNI
	}
	if c.Congestion != "" {
		m["congestion-controller"] = c.Congestion
	}
	if c.IPStack != "" {
		m["ip-stack"] = map[string]any{"mode": c.IPStack}
	}
	return m
}

// loadWARPNode builds the optional WARP exit from the configs table.
//
// Returns nil when the feature is off, the JSON is unreadable, or the stored
// endpoint is incomplete. Serving silence is deliberate: a malformed WARP block
// must never break an otherwise healthy subscription.
func loadWARPNode(values map[string]string) *node.ProxyNode {
	if cfgInt(values, "warp_enabled", 0) == 0 {
		return nil
	}
	raw := cfgString(values, "warp_config", "")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var c warpConfig
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return nil
	}
	if c.Name == "" {
		c.Name = "WARP"
	}
	if c.MTU <= 0 {
		c.MTU = 1280
	}
	if c.Network == "" {
		c.Network = "h3"
	}
	if !validWARPEndpoint(c) {
		return nil
	}
	n, err := node.New(c.clashMap())
	if err != nil {
		return nil
	}
	return n
}

// warpRegion returns the region label used for subscription grouping. The
// measured landing zone of this line is the US west coast (LAX), so that is
// the fallback when the config does not state one.
func warpRegion(values map[string]string) string {
	raw := cfgString(values, "warp_config", "")
	var c warpConfig
	if raw != "" && json.Unmarshal([]byte(raw), &c) == nil && c.Region != "" {
		return c.Region
	}
	return "US"
}

// pushWARP appends the WARP exit to the generator when the feature is enabled.
//
// sing-box and links generators skip masque, so a subscription in those
// formats simply will not carry the exit. That is the intended degradation: no
// format is broken by enabling it.
func pushWARP(values map[string]string, gen interface {
	Push(*node.ProxyNode, string)
}) {
	n := loadWARPNode(values)
	if n == nil {
		return
	}
	name := cfgString(values, "warp_name", "WARP")
	if region := warpRegion(values); region != "" {
		if rg, ok := gen.(interface {
			PushWithRegion(*node.ProxyNode, string, string)
		}); ok {
			rg.PushWithRegion(n, name, region)
			return
		}
	}
	gen.Push(n, name)
}
