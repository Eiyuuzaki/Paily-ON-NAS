package distribution

import (
	"crypto/sha256"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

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
	if strings.TrimSpace(c.Server) == "" ||
		c.Port <= 0 || c.Port > 65535 ||
		strings.TrimSpace(c.PrivateKey) == "" ||
		strings.TrimSpace(c.PublicKey) == "" {
		return false
	}
	// MTU is defaulted to 1280 before validation; anything above a
	// standard path MTU cannot dial.
	if c.MTU <= 0 || c.MTU > 1500 {
		return false
	}
	// The MASQUE adapter parses "ip" as a prefixed host address (/32 or
	// /128); a bare address or a wider prefix is a config error.
	ip, network, err := net.ParseCIDR(strings.TrimSpace(c.IP))
	if err != nil || ip == nil {
		return false
	}
	if ones, bits := network.Mask.Size(); ones != bits || ip.String() != network.IP.String() {
		return false
	}
	switch c.Network {
	case "h3", "h2", "quic":
	default:
		return false
	}
	switch c.Congestion {
	case "", "bbr", "cubic", "new_reno", "brutal", "brutal2":
	default:
		return false
	}
	switch c.IPStack {
	case "", "gvisor", "system", "dual-stack", "ipv4", "ipv6":
	default:
		return false
	}
	return true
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

// warpValidateCalls counts real Validate invocations (cache misses), so a
// test can prove an unchanged config is not re-validated per request.
var warpValidateCalls atomic.Int64

// warpValidationCache retains recent config verdicts (R16 B-5): a
// single-entry cache re-ran Validate on every A->B->A config switch, and
// each Validate leaks a discarded gVisor stack. Bounded; cleared when full.
var warpValidationCache struct {
	sync.Mutex
	entries map[[sha256.Size]byte]bool
}

// validateWARPNode reports whether the node may be served, caching the
// verdict per config hash. Validate runs the full mihomo parse, which
// constructs a gVisor network stack (wireguard.NewStackDevice) whose handle
// is discarded without Close; loadWARPNode runs on every distribution
// request, so validating per request leaked one stack per poll
// (cross-review M1). Validation stays under the lock so concurrent
// requests with the same config cannot construct duplicate stacks.
func validateWARPNode(n *node.ProxyNode, c warpConfig) bool {
	// Name and Region are presentation metadata, not part of the Clash node.
	c.Name = ""
	c.Region = ""
	encoded, err := json.Marshal(c)
	if err != nil {
		warpValidateCalls.Add(1)
		return warpNodeValidationVerdict(n)
	}
	hash := sha256.Sum256(encoded)

	warpValidationCache.Lock()
	defer warpValidationCache.Unlock()

	if verdict, ok := warpValidationCache.entries[hash]; ok {
		return verdict
	}

	warpValidateCalls.Add(1)
	verdict := warpNodeValidationVerdict(n)
	if len(warpValidationCache.entries) >= 16 {
		clear(warpValidationCache.entries)
	}
	if warpValidationCache.entries == nil {
		warpValidationCache.entries = make(map[[sha256.Size]byte]bool)
	}
	warpValidationCache.entries[hash] = verdict
	return verdict
}

// warpNodeValidationVerdict runs the full parse. One error is not a config
// fault: ParseProxy also constructs the TUN device, and a build without
// with_gvisor cannot construct the (valid) gVisor stack. The production
// build carries the tag; a tag-less build must not silently drop a
// structurally valid exit.
func warpNodeValidationVerdict(n *node.ProxyNode) bool {
	if err := n.Validate(); err != nil {
		return strings.Contains(err.Error(), "gVisor is not included in this build")
	}
	return true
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
	c.Server = strings.TrimSpace(c.Server)
	c.IP = strings.TrimSpace(c.IP)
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
	// node.New only checks type/name presence; Validate runs the full
	// parse, so a config that renders but cannot dial is dropped here
	// instead of shipped (audit 4-6). The verdict is cached per config
	// hash: Validate constructs a gVisor stack per call (cross-review M1).
	if !validateWARPNode(n, c) {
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
func pushWARP(values map[string]string, taken map[string]struct{}, gen interface {
	Push(*node.ProxyNode, string)
}) {
	n := loadWARPNode(values)
	if n == nil {
		return
	}
	name := cfgString(values, "warp_name", "WARP")
	// Clash clients reject duplicate proxy names outright; a pool node
	// already carrying the WARP name must not take the whole
	// subscription down with it (audit 4-6).
	if _, dup := taken[name]; dup {
		base := name
		for i := 2; ; i++ {
			name = base + "-" + strconv.Itoa(i)
			if _, dup := taken[name]; !dup {
				break
			}
		}
	}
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
