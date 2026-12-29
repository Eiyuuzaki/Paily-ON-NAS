// Package naming generates human-readable node names from an expr-lang template.
package naming

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cfhost"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

//go:embed flags.json
var flagsJSON []byte

//go:embed cfcolo.txt
var cfColoData []byte

// cfColo maps a measured CF /24 to the edge colo it lands on from our line.
// CF anycast entry IPs do not sit in the country their address is registered
// to, so a name prefix like "CF-US" records where the IP was sourced, not
// where traffic enters. Measured colo overrides the prefix.
var cfColo []struct {
	Net  *net.IPNet
	Colo string
}

type flagEntry struct {
	Emoji string `json:"emoji"`
	Name  string `json:"name"`
}

// flagsEmoji maps ISO region code → emoji flag.
// flagsName  maps ISO region code → full country/territory name.
var (
	flagsEmoji map[string]string
	flagsName  map[string]string
)

func init() {
	for _, line := range strings.Split(string(cfColoData), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if _, n, err := net.ParseCIDR(f[0]); err == nil {
			cfColo = append(cfColo, struct {
				Net  *net.IPNet
				Colo string
			}{n, strings.ToUpper(f[1])})
		}
	}
	var raw map[string]flagEntry
	if err := json.Unmarshal(flagsJSON, &raw); err != nil {
		panic("naming: failed to parse flags.json: " + err.Error())
	}
	flagsEmoji = make(map[string]string, len(raw))
	flagsName = make(map[string]string, len(raw))
	for code, fe := range raw {
		flagsEmoji[code] = fe.Emoji
		flagsName[code] = fe.Name
	}
}

// regionOrder defines the preferred display/selection order for known regions.
// Keep this list in sync with product expectations.
var regionOrder = []string{
	"HK", "TW", "JP", "SG", "US", "UK", "GB", "KR", "DE", "FR",
	"AU", "CA", "NL", "RU", "IN", "BR", "TR", "TH", "MY", "PH",
	"ID", "VN", "AR", "MX", "IT", "ES", "PL", "SE", "NO", "FI",
	"CH", "AT", "BE", "DK", "PT", "CZ", "HU", "RO", "ZA", "AE",
	"SA", "IL", "EG", "NG", "UA",
}

// RegionOrder returns the configured preferred region order.
func RegionOrder() []string {
	out := make([]string, len(regionOrder))
	copy(out, regionOrder)
	return out
}

// nodeFields holds the values passed to the naming expression as node.*.
type nodeFields struct {
	Region         string          `expr:"region"`
	RegionFlag     string          `expr:"region_flag"`
	Grade          string          `expr:"grade"`
	Confidence     string          `expr:"confidence"`
	Score          float64         `expr:"score"`
	Seq            string          `expr:"seq"`
	Server         string          `expr:"server"`
	Protocol       string          `expr:"protocol"`
	Alive          bool            `expr:"alive"`
	Streaming      map[string]bool `expr:"streaming"`
	Sponsor        string          `expr:"sponsor"`
	SourcePriority int             `expr:"source_priority"` // 0=公益, 1=机场/付费, 2=最高
	EntryRegion    string          `expr:"entry_region"`    // 入口地区（CF 名字前缀推断，非CF=出口）
	EntryFlag      string          `expr:"entry_flag"`
	// EntryRegionKnown distinguishes a measured/inferred entry region
	// from the exit-region fallback used when the colo is unknown.
	EntryRegionKnown bool `expr:"entry_region_known"`
	// Speed is the measured single-flow throughput of the entry ("18M"),
	// empty when unmeasured. Latency cannot stand in for it: see speedLabel.
	Speed string `expr:"speed"`
	// EntryKind is "cf" for a first-party Cloudflare anycast entry, "relay" for
	// a third-party relay, "" for a hostname. A relay's Speed describes its own
	// uplink, so the template should say so rather than imply edge capacity.
	EntryKind string `expr:"entry_kind"`
}

// namingEnv is the top-level context for the node naming expression.
type namingEnv struct {
	Node        nodeFields `expr:"node"`
	UnlockFlags string     `expr:"unlock_flags"`
	FilterMode  string     `expr:"filter_mode"`
}

// nodeGrade prefers the band the checker actually measured (stored as
// nodes.grade from effective latency). Nodes that have not been re-scored since
// the switch fall back to the older score-based band so nothing goes blank.
func nodeGrade(entry *cache.NodeCacheEntry, gradeS, gradeA, gradeB, gradeC float64) string {
	if entry.Grade != "" {
		return entry.Grade
	}
	return gradeFromScore(entry.Score, gradeS, gradeA, gradeB, gradeC)
}

// defaultTemplate is used when no node_name_template config entry exists.
// The grade/speed block and its " · " separator are conditional so a node
// with neither a grade nor a measured speed does not render a leading
// separator (friend item 13 tail).
const defaultTemplate = `(unlock_flags != "" ? "[" + unlock_flags + "] " : "") + (node.grade != "" ? node.grade + (node.speed != "" ? " " + node.speed + (node.entry_kind == "relay" ? " R" : "") : "") : node.speed + (node.speed != "" && node.entry_kind == "relay" ? " R" : "")) + (node.grade != "" || node.speed != "" ? " · " : "") + (node.entry_region == "" || node.entry_region == node.region ? node.region_flag + node.region : node.entry_region + "→" + node.region) + " " + node.seq + (node.sponsor != "" ? " [" + node.sponsor + "]" : "")`

// legacyDefaultTemplate is the pre-fix default. Databases seeded before the
// fix still hold it as their stored template, so Render normalizes its
// orphan-separator output the same way.
const legacyDefaultTemplate = `(unlock_flags != "" ? "[" + unlock_flags + "] " : "") + node.grade + (node.speed != "" ? " " + node.speed + (node.entry_kind == "relay" ? " R" : "") : "") + " · " + (node.entry_region == "" || node.entry_region == node.region ? node.region_flag + node.region : node.entry_region + "→" + node.region) + " " + node.seq + (node.sponsor != "" ? " [" + node.sponsor + "]" : "")`

// cfNameRe extracts the region from a self-built CF node name like CF-HKG-245
// (optional single-letter account segment, e.g. CF-C-SG-01).
var cfNameRe = regexp.MustCompile(`"name"\s*:\s*"CF-(?:[A-Z]-)?([A-Z]{2,3})-`)

// coloRegion maps a CF edge colo code to an ISO region code.
var coloRegion = map[string]string{
	"HKG": "HK", "NRT": "JP", "KIX": "JP", "ICN": "KR", "SIN": "SG",
	"LAX": "US", "SJC": "US", "SEA": "US", "ORD": "US", "DFW": "US",
	"IAD": "US", "EWR": "US", "ATL": "US", "MIA": "US",
	"LHR": "GB", "FRA": "DE", "AMS": "NL", "CDG": "FR", "SYD": "AU",
	"TPE": "TW", "KHH": "TW", "BKK": "TH", "KUL": "MY", "SGN": "VN", "MNL": "PH",
	"MFM": "MO", // Macau: the edge code is the airport IATA, not a country prefix
	// Second-tier US edges, observed landing entries on 2026-12-06. An unmapped
	// colo yields no region at all, and a node with no region is dropped by the
	// distributor, so every edge the sweep can actually reach needs an entry here.
	"PDX": "US", "CMH": "US", "PHX": "US", "SLC": "US", "SAN": "US", "DEN": "US",
	"BOM": "IN", // Mumbai
}

// Measured entry colo lives in the entry_ips table (filled by core's passive
// refresh and by the periodic discovery scan). Read it through a small cache so
// naming one subscription does not hit the database per node.
var (
	coloMu  sync.RWMutex
	coloMap = map[string]string{}
	coloExp time.Time
	// coloRefreshing is the singleflight claim: one goroutine refreshes
	// while concurrent subscription requests keep serving the stale map
	// (reaudit5 concurrency L7).
	coloRefreshing bool
)

const coloTTL = 5 * time.Minute

// coloFailBackoff keeps a failing entry_ips read from being retried by
// every subscription request.
const coloFailBackoff = 30 * time.Second

func refreshEntryColo(ctx context.Context, db *gorm.DB) {
	if db == nil {
		return
	}
	coloMu.Lock()
	if time.Now().Before(coloExp) || coloRefreshing {
		coloMu.Unlock()
		return
	}
	coloRefreshing = true
	coloMu.Unlock()
	defer func() {
		coloMu.Lock()
		coloRefreshing = false
		coloMu.Unlock()
	}()
	type row struct {
		IP   string
		Colo string
	}
	var rows []row
	// Bounded and detached from the claiming request's cancellation:
	// other requests are serving stale behind this refresh, so one
	// client disconnecting must not abort it, and a hung query must
	// not hold the claim (or a pool connection) indefinitely.
	queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := db.WithContext(queryCtx).Raw("SELECT ip, colo FROM entry_ips WHERE colo <> ''").Scan(&rows).Error; err != nil {
		coloMu.Lock()
		coloExp = time.Now().Add(coloFailBackoff)
		coloMu.Unlock()
		log.Warn().Err(err).Msg("naming: entry colo refresh failed; serving stale cache")
		return
	}
	m := make(map[string]string, len(rows))
	for _, r := range rows {
		if r.Colo != "" {
			ip, ok := canonicalColoIP(r.IP)
			if !ok {
				continue
			}
			m[ip] = strings.ToUpper(r.Colo)
		}
	}
	coloMu.Lock()
	coloMap = m
	coloExp = time.Now().Add(coloTTL)
	coloMu.Unlock()
	// One line per refresh: a silent failure here shows up only as missing colo
	// labels, which look identical to an entry that was never scanned.
	log.Info().Int("rows", len(rows)).Int("colo", len(m)).
		Msg("naming: entry cache refreshed")
}

// cfOfficialV4 are Cloudflare's published anycast ranges (GET /client/v4/ips).
// Used only to tell a first-party edge from a third-party relay in the node
// name: a relay reaches Cloudflare from its own host, so its measured
// throughput describes THAT MACHINE's uplink, not the edge (2026-11-27: two
// HK relays measured 28.5 and 0.78 MB/s through the same HKG colo).
var cfOfficialV4 = mustCIDRs(
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22",
	"141.101.64.0/18", "108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20",
	"197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13",
	"104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
)

// cfOfficialV6 are Cloudflare's published IPv6 anycast ranges
// (GET /client/v4/ips); a CF IPv6 entry is first-party, not a relay.
var cfOfficialV6 = mustCIDRs(
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32",
	"2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32",
)

// IsCFWorkerHost reports whether sni names a Cloudflare-hosted Worker or Pages
// project.
//
// Callers use this to decide whether a measured edge colo can stand in for the
// exit region. The substitution is valid only when a Worker terminates the
// request: it runs at the edge that accepted the connection and its own sockets
// leave from that same edge, so the entry colo IS the exit.
//
// A node whose SNI is an ordinary domain that merely transits Cloudflare does
// not qualify — its traffic is forwarded on and leaves from somewhere else
// (2026-12-05: an Altare node dialling an AWS Tokyo preferred-entry IP measured
// colo NRT but exited via 172.241.7.161 / colo SIN).
func IsCFWorkerHost(sni string) bool {
	// The suffix test lives in cfhost so the cache can use it without an import
	// cycle (naming imports cache). This stays as the stable name the checker
	// calls; do not duplicate the predicate elsewhere.
	return cfhost.IsWorkerHost(sni)
}

func mustCIDRs(cidrs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		if _, n, err := net.ParseCIDR(c); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// entrySNI returns the hostname a node presents during the TLS handshake.
//
// The field is spelled "servername" in the stored clash JSON and "sni" in some
// source formats, so both are read.
func entrySNI(e *cache.NodeCacheEntry) string {
	if e == nil || e.ProxyNode == nil {
		return ""
	}
	m := e.ProxyNode.ClashMap()
	for _, k := range []string{"servername", "sni"} {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// entryKind labels where a node's dial target sits: "cf" for a first-party
// Cloudflare anycast address, "relay" for a third-party machine that forwards
// to a Cloudflare Worker, "" otherwise.
//
// "relay" requires the SNI to name a Worker host, not merely that the server
// is an IP. A plain HTTP proxy dials its own address and exits there — nothing is
// forwarded to Cloudflare — so calling it a relay said nothing true and nothing
// useful. Measured 2026-12-05: 45 of 54 HTTP nodes carried the marker while only
// 231 of 528 non-Cloudflare IP nodes dialled a Worker at all; the other 392 had
// no SNI and were direct exits.
//
// The distinction matters because a relay's Speed describes THAT MACHINE's
// uplink, while a direct exit's describes the exit itself. Saying "relay" when
// the number is the exit's own throughput is worse than saying nothing.
func entryKind(server, sni string) string {
	a := net.ParseIP(strings.TrimSpace(server))
	if a == nil {
		return ""
	}
	for _, n := range cfOfficialV4 {
		if n.Contains(a) {
			return "cf"
		}
	}
	for _, n := range cfOfficialV6 {
		if n.Contains(a) {
			return "cf"
		}
	}
	if !IsCFWorkerHost(sni) {
		return ""
	}
	return "relay"
}

// speedLabel renders a throughput reading as the short tag carried in node
// names: "18M" for 18 MB/s, "0.8M" below one, "" when unmeasured.
//
// It exists because latency ranks the wrong path on a China Mobile line: the
// Hong Kong edge this line reaches in 47 ms throttles each flow to under
// 1 MB/s while a US West edge at 188 ms carried 18.7 MB/s over a 50 MB pull.
// Without a visible number the two are indistinguishable in a client that
// sorts by latency, which is exactly how the slow one keeps winning.
//
// The reading comes from the checker's own per-node deep check
// (NodeCacheEntry.SpeedKbps). It used to come from entry_ips, which is keyed by
// ENTRY IP: a domain-based node could never match it, and for an IP-based node
// the label described the entry hop rather than the node the user dials.
// Measured 2026-12-04: only 21 of the 92 entry IPs in the live subscription had
// a reading, so 79% of names carried no speed tag, every domain node included.
func speedLabel(kbps int) string {
	if kbps <= 0 {
		return ""
	}
	// 8000 kbps = 1 MB/s (8 bits per byte). This is a BYTE rate, not a bit rate:
	// the tag reads "47M" for 47 MB/s, which is ~376 Mbps. The variable used to be
	// named mbps, which invited exactly the opposite reading.
	mbs := float64(kbps) / 8000
	if mbs >= 10 {
		return fmt.Sprintf("%.0fM", mbs)
	}
	return fmt.Sprintf("%.1fM", mbs)
}

// entryColo returns the measured colo for an entry IP, if known.
func entryColo(ip string) (string, bool) {
	ip, ok := canonicalColoIP(ip)
	if !ok {
		return "", false
	}
	coloMu.RLock()
	defer coloMu.RUnlock()
	c, ok := coloMap[ip]
	return c, ok
}

func canonicalColoIP(s string) (string, bool) {
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil {
		return "", false
	}
	return ip.String(), true
}

// ColoCandidates returns the /24 CIDRs known to have landed on a fast edge from
// this line, for the discovery scan to re-verify.
func ColoCandidates() []string {
	out := make([]string, 0, len(cfColo))
	for _, e := range cfColo {
		out = append(out, e.Net.String())
	}
	return out
}

// coloForIP returns the measured edge colo for an entry IP (matched by /24).
func coloForIP(ip string) string {
	a := net.ParseIP(strings.TrimSpace(ip))
	if a == nil {
		return ""
	}
	for _, e := range cfColo {
		if e.Net.Contains(a) {
			return e.Colo
		}
	}
	return ""
}

// EntryRegionOf returns the region a CF node is actually entered from, or "".
// server is the node's dialable server (IPv4); raw may carry an IPv6 entry, so
// both are tried against the measured colo map.
func EntryRegionOf(raw, server string) string { return entryRegionOf(raw, server) }

func entryRegionOf(raw, server string) string {
	// Only self-built CF nodes have a meaningful entry region; for everything
	// else traffic enters exactly where it exits.
	m := cfNameRe.FindStringSubmatch(raw)
	if len(m) < 2 {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) == nil {
		if s, ok := obj["server"].(string); ok {
			if c, ok := entryColo(s); ok {
				if r, ok := coloRegion[c]; ok {
					return r
				}
			}
			// Fall back to the embedded scan snapshot; it goes stale (measured
			// 2026-11-17: 4 of 12 entries had drifted), hence live data first.
			if r, ok := coloRegion[coloForIP(s)]; ok {
				return r
			}
		}
	}
	if c, ok := entryColo(server); ok {
		if r, ok := coloRegion[c]; ok {
			return r
		}
	}
	if r, ok := coloRegion[coloForIP(server)]; ok {
		return r
	}
	// The colo table has no entry: the entry region is UNKNOWN, not the name's
	// region fragment — the name is where the IP was sourced, not a fact
	// (P1-C).
	return ""
}

// gradeFromScore maps a numeric score to a letter grade using thresholds from
// the configs table.
//
// S exists because the A band had become meaningless: after the probing fix the
// CF pool clustered around 0.71-0.78, so the old A≥0.75 boundary ran straight
// through the middle of the mass and a 20ms wobble flipped a node between A and
// B. Defaults (calibrated on 844 live CF nodes): S≥0.85 (top ~0.5%), A≥0.78
// (~2.7%), B≥0.60 (~32%), C≥0.35 (~56%), else D.
func gradeFromScore(score float64, gradeS, gradeA, gradeB, gradeC float64) string {
	switch {
	case score <= 0:
		// Missing evidence is not a measured worst-grade result (Astra-13).
		return ""
	case score >= gradeS:
		return "S"
	case score >= gradeA:
		return "A"
	case score >= gradeB:
		return "B"
	case score >= gradeC:
		return "C"
	default:
		return "D"
	}
}

// flagFor returns the emoji flag for a region code, or an empty string if unknown.
func flagFor(region string) string {
	return flagsEmoji[strings.ToUpper(region)]
}

// RegionName returns the full country/territory name for an ISO region code.
// Falls back to the code itself if not found in flags.json.
func RegionName(code string) string {
	if name, ok := flagsName[strings.ToUpper(code)]; ok {
		return name
	}
	return code
}

// seqID formats a region-scoped sequence number, e.g. region="HK", seq=1 → "hk01".
func seqID(region string, seq int) string {
	return fmt.Sprintf("%02d", seq)
}

// NameConfig carries the per-generation naming inputs. One load per
// subscription generation replaces the five per-node config queries Render
// used to run (a thousand-node subscription meant five thousand round trips).
type NameConfig struct {
	GradeS, GradeA, GradeB, GradeC float64
	Template                       string
}

// LoadNameConfig reads the naming inputs in one query and refreshes the
// entry-colo cache, falling back to the same defaults configFloat carried on
// any error.
func LoadNameConfig(ctx context.Context, db *gorm.DB) *NameConfig {
	cfg, _ := LoadNameConfigWithError(ctx, db)
	return cfg
}

// LoadNameConfigWithError is LoadNameConfig for callers that must fail
// closed instead of silently renaming every node with defaults when the
// naming rows cannot be read (reaudit5 L8). The returned config is the
// default-filled one even on error.
func LoadNameConfigWithError(ctx context.Context, db *gorm.DB) (*NameConfig, error) {
	cfg := &NameConfig{
		GradeS:   0.85,
		GradeA:   0.78,
		GradeB:   0.60,
		GradeC:   0.35,
		Template: defaultTemplate,
	}
	refreshEntryColo(ctx, db)
	var rows []model.Config
	if err := db.WithContext(ctx).
		Where("key IN ?", []string{"grade_s_min", "grade_a_min", "grade_b_min", "grade_c_min", "node_name_template"}).
		Find(&rows).Error; err != nil {
		return cfg, err
	}
	grades := map[string]*float64{
		"grade_s_min": &cfg.GradeS,
		"grade_a_min": &cfg.GradeA,
		"grade_b_min": &cfg.GradeB,
		"grade_c_min": &cfg.GradeC,
	}
	for _, r := range rows {
		if target, ok := grades[r.Key]; ok {
			var f float64
			if _, err := fmt.Sscanf(r.Value, "%f", &f); err == nil {
				*target = f
			}
			continue
		}
		if r.Key == "node_name_template" && strings.TrimSpace(r.Value) != "" {
			cfg.Template = r.Value
		}
	}
	if cfg.Template != defaultTemplate {
		if err := ValidateTemplate(cfg.Template); err != nil {
			log.Warn().Err(err).Msg("naming: stored template invalid; using default")
			cfg.Template = defaultTemplate
		}
	}
	return cfg, nil
}

// Render generates a display name for a node using the configured expr template.
//
//   - entry: the node cache entry
//   - seqNo: 1-based sequence number within the region
//   - unlockFlags: pre-assembled unlock flag string (e.g. "Netflix|Disney+")
//   - filterMode: "select" or "mark"
//   - preset: distribution preset ("common"/"all"/"other"); non-common uses full region name
//   - cfg: naming inputs loaded once per generation via LoadNameConfig
func Render(ctx context.Context, entry *cache.NodeCacheEntry, seqNo int, unlockFlags, filterMode, preset string, cfg *NameConfig) string {

	region := strings.ToUpper(entry.Region)
	if region == "" {
		region = "UN"
	}
	entryRegion := entryRegionOf(entry.Raw, entry.Server)
	entryRegionKnown := entryRegion != ""
	if entryRegion == "" {
		entryRegion = region
	}

	// For non-common presets use the full country name instead of the ISO code.
	regionDisplay := region
	if preset != "common" && preset != "" {
		regionDisplay = RegionName(region)
	}
	// Compare region codes before rendering display names: the
	// template's same-region test compares entry_region to region, and
	// a code ("HK") never equals a display name ("Hong Kong"), which
	// marked same-region nodes as cross-region (audit A17).
	entryRegionDisplay := entryRegion
	if preset != "common" && preset != "" {
		entryRegionDisplay = RegionName(entryRegion)
	}
	if strings.EqualFold(entryRegion, region) {
		entryRegionDisplay = regionDisplay
	}

	env := namingEnv{
		Node: nodeFields{
			Region:           regionDisplay,
			RegionFlag:       flagFor(region),
			Grade:            nodeGrade(entry, cfg.GradeS, cfg.GradeA, cfg.GradeB, cfg.GradeC),
			Confidence:       entry.Confidence,
			Score:            entry.Score,
			Seq:              seqID(region, seqNo),
			Server:           entry.Server,
			Speed:            speedLabel(entry.SpeedKbps),
			EntryKind:        entryKind(entry.Server, entrySNI(entry)),
			Protocol:         entry.Protocol,
			Alive:            entry.Alive,
			Streaming:        entry.StreamingResult,
			Sponsor:          entry.SponsorText,
			SourcePriority:   entry.SourcePriority,
			EntryRegion:      entryRegionDisplay,
			EntryFlag:        flagFor(entryRegion),
			EntryRegionKnown: entryRegionKnown,
		},
		UnlockFlags: unlockFlags,
		FilterMode:  filterMode,
	}

	name, err := filter.EvalString(cfg.Template, env)
	if err != nil || strings.TrimSpace(name) == "" {
		reason := "empty result"
		if err != nil {
			reason = err.Error()
		}
		log.Warn().Str("reason", reason).Str("region", region).
			Str("seq", env.Node.Seq).Msg("naming: template failed; using fallback")
		// Empty names can invalidate the client's whole subscription (D-03).
		return fmt.Sprintf("%s %s", region, seqID(region, seqNo))
	}
	if cfg.Template == defaultTemplate || cfg.Template == legacyDefaultTemplate {
		// The legacy default emits an orphan " · " when grade and speed are
		// both empty; strip it so stored templates render cleanly too.
		name = strings.TrimSpace(name)
		name = strings.TrimPrefix(name, "· ")
		name = strings.Replace(name, "]  · ", "] ", 1)
		name = strings.TrimSpace(name)
	}
	return name
}
