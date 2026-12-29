// Package filter provides the expr-lang expression evaluation engine used by
// the filtering and naming subsystems.
package filter

import (
	"net"
	"sort"
	"strings"
)

// SourceInfo is a condensed view of a source used inside node filter expressions.
type SourceInfo struct {
	ID         string
	Type       string // "subscribe" | "node"
	Identifier string
	Info       string
	Status     string // "active" | "dead"
	Content    string
	Priority   int // 0=公益, 1=机场/付费, 2=最高
}

// NodeFilterEnv is the evaluation context for node filter expressions.
// Fields are flat (not nested) so expressions are written as e.g. Region == "HK".
type NodeFilterEnv struct {
	Server    string
	Protocol  string
	Password  string
	Hash      string
	Region    string
	Alive     bool
	Score     float64
	Latency   int // latest initial-check latency in ms; -1 = unreachable
	SourceIDs []string
	Sources   []SourceInfo   // full source details for this node
	RawConfig map[string]any // parsed clash proxy config map
	Streaming map[string]bool
	// SourcePriority is the max priority across all sources for this node.
	SourcePriority int
	// IsChainEntry marks a node kept in cache only because it can serve as a
	// chain entry (domestic relay). Such nodes are never emitted as standalone
	// exits; the distribution layer uses them solely as dialer-proxy targets.
	// Always false during expression evaluation: chain-entry status is an
	// output of the rebuild, after the exit filter rejects a node that still
	// qualifies as an entry (see chainEntryCandidate).
	IsChainEntry bool
}

// SourceFilterEnv is the evaluation context for source filter expressions.
type SourceFilterEnv struct {
	ID         string
	Identifier string
	Info       string
	Content    string
	Priority   int
	Status     string // "active" | "dead"
	Type       string // "subscribe" | "node"
	Origin     string // self-built | paid-airport | public-airport | free-list | aggregator | wild
}

// SourceData carries the source fields shared by cache and handler loaders.
type SourceData struct {
	ID         string
	Type       string
	Identifier string
	Info       string
	Status     string
	Content    string
	Priority   int
}

// BuildSourceInfos keeps source expressions independent of the loading path.
func BuildSourceInfos(srcs []SourceData) []SourceInfo {
	if len(srcs) == 0 {
		return nil
	}
	out := make([]SourceInfo, len(srcs))
	for i, s := range srcs {
		out[i] = SourceInfo{
			ID:         s.ID,
			Type:       s.Type,
			Identifier: s.Identifier,
			Info:       s.Info,
			Status:     s.Status,
			Content:    s.Content,
			Priority:   s.Priority,
		}
	}
	return out
}

// MaxSourcePriority uses the same zero floor as nodes without sources.
func MaxSourcePriority(srcs []SourceData) int {
	priority := 0
	for _, s := range srcs {
		if s.Priority > priority {
			priority = s.Priority
		}
	}
	return priority
}

// NodeEnvInputs contains the measured and stored inputs to a node expression.
type NodeEnvInputs struct {
	Server         string
	Protocol       string
	Password       string
	Hash           string
	Region         string
	Alive          bool
	Score          float64
	Latency        int
	HasLatency     bool
	SourceIDs      []string
	Sources        []SourceInfo
	SourcePriority int
	RawConfig      map[string]any
	Streaming      map[string]bool
}

// RewriteIPv6RawServer returns raw with its "server" replaced by the
// node's IPv4 server when the raw server is an IPv6 literal and the
// node server is IPv4 (F1-2): probes already dial the IPv4 entry and
// clients cannot reach the v6 one, so every path that interprets the
// raw config must see the same server. The input map is never mutated:
// a shallow copy is returned only when a rewrite applies.
func RewriteIPv6RawServer(raw map[string]any, server string) map[string]any {
	rs, ok := raw["server"].(string)
	if !ok {
		return raw
	}
	ip := net.ParseIP(strings.TrimSpace(rs))
	if ip == nil || ip.To4() != nil {
		return raw
	}
	sip := net.ParseIP(strings.TrimSpace(server))
	if sip == nil || sip.To4() == nil {
		return raw
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		out[k] = v
	}
	out["server"] = server
	return out
}

// NewNodeEnv is the single constructor for node filter environments: preview,
// search and distribution must interpret the same stored evidence the same
// way, or an expression tuned in preview silently selects a different set in
// distribution (A-02). Semantics fixed here for every caller:
//
//   - Latency: no initial-check row (HasLatency=false) reads as -1, the
//     documented unreachable sentinel; a stored reading passes through.
//   - Region: normalized to a two-letter upper-case code, "" otherwise.
//   - Streaming: copied, then AI-gated (see ApplyAIGate).
//   - RawConfig: server rewritten IPv6→node IPv4 (see RewriteIPv6RawServer).
//   - SourceIDs/Sources: sorted copies (by ID), so index expressions mean
//     the same thing on every loading path (R15/A-9).
//   - Alive: the node's real alive flag, passed explicitly (rebuild's query
//     already restricts to alive nodes, so it passes n.Alive like everyone).
//
// Score is deliberately caller-supplied: rebuild evaluates per tag, while
// preview/search have no tag in scope and use nodes.score. IsChainEntry
// stays false because chain-entry status is an evaluation output.
func NewNodeEnv(in NodeEnvInputs) NodeFilterEnv {
	latency := -1
	if in.HasLatency {
		latency = in.Latency
	}
	region := normalizeRegion(in.Region)
	sourceIDs := in.SourceIDs
	if in.SourceIDs != nil {
		sourceIDs = make([]string, len(in.SourceIDs))
		copy(sourceIDs, in.SourceIDs)
		sort.Strings(sourceIDs)
	}
	sources := in.Sources
	if in.Sources != nil {
		sources = make([]SourceInfo, len(in.Sources))
		copy(sources, in.Sources)
		sort.SliceStable(sources, func(i, j int) bool {
			return sources[i].ID < sources[j].ID
		})
	}
	var streaming map[string]bool
	if in.Streaming != nil {
		streaming = make(map[string]bool, len(in.Streaming))
		for k, v := range in.Streaming {
			streaming[k] = v
		}
	}
	ApplyAIGate(region, streaming)
	return NodeFilterEnv{
		Server:         in.Server,
		Protocol:       in.Protocol,
		Password:       in.Password,
		Hash:           in.Hash,
		Region:         region,
		Alive:          in.Alive,
		Score:          in.Score,
		Latency:        latency,
		SourceIDs:      sourceIDs,
		Sources:        sources,
		SourcePriority: in.SourcePriority,
		RawConfig:      RewriteIPv6RawServer(in.RawConfig, in.Server),
		Streaming:      streaming,
	}
}

// unsupportedAIRegions are countries OpenAI does not serve. Reaching
// chatgpt.com from one of them is not "access".
var unsupportedAIRegions = map[string]struct{}{
	"CN": {}, "HK": {}, "MO": {}, "RU": {}, "IR": {}, "KP": {}, "CU": {}, "SY": {},
}

// aiRegionCodes contains the 249 ISO 3166-1 alpha-2 codes plus XK (Kosovo).
// The alpha-3 conversion table covers only a subset of these regions.
const aiRegionCodes = `
AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ
BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR
CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR
GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU
ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ
LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ
MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF
PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI
SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR
TT TV TW TZ UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS XK YE YT ZA ZM ZW
`

var knownAIRegions = make(map[string]struct{}, 250)

func init() {
	for _, code := range strings.Fields(aiRegionCodes) {
		knownAIRegions[code] = struct{}{}
	}
}

// ApplyAIGate filters how streaming evidence is read, rather than rewriting
// historical measurement rows (P1-C). It mutates only the supplied map;
// NewNodeEnv copies its input first.
// Unlike quota accounting, this gate grants a capability and must fail closed:
// empty, UN, and other unrecognized codes cannot support an access claim.
func ApplyAIGate(region string, streaming map[string]bool) {
	if streaming == nil || !streaming["access-chatgpt"] {
		return
	}
	normalized := normalizeRegion(region)
	_, known := knownAIRegions[normalized]
	if _, bad := unsupportedAIRegions[normalized]; bad || !known {
		streaming["access-chatgpt"] = false
	}
}

// NormalizeRegion canonicalises a region to a two-letter upper-case code,
// mapping recognized alpha-3 codes and dropping other values. Two-letter
// ASCII codes, including UN, retain the existing pass-through behavior.
// F1-21: alpha-3 from a checker/GeoIP source previously normalized to ""
// and silently bypassed the AI gate and region quotas.
func NormalizeRegion(s string) string {
	s = strings.TrimSpace(s)
	if len(s) != 2 && len(s) != 3 {
		return ""
	}
	// ASCII-validate before ToUpper (R11): Unicode case folding maps
	// non-ASCII letters into ASCII (long-s ſ -> S, dotless ı -> I), so
	// "ſg"/"ſgp" previously normalized to SG — a forged region that
	// could claim a supported AI region or another region's quota.
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
			return ""
		}
	}
	s = strings.ToUpper(s)
	if len(s) == 2 {
		return s
	}
	return regionAlpha3ToAlpha2[s]
}

// regionAlpha3ToAlpha2 keeps recognized alpha-3 values compatible with
// downstream alpha-2 exact-match logic (F1-21). XKX is commonly used for Kosovo.
var regionAlpha3ToAlpha2 = map[string]string{
	"CHN": "CN", "HKG": "HK", "MAC": "MO", "TWN": "TW",
	"JPN": "JP", "KOR": "KR", "PRK": "KP", "SGP": "SG",
	"USA": "US", "GBR": "GB", "DEU": "DE", "FRA": "FR",
	"NLD": "NL", "RUS": "RU", "IRN": "IR", "CUB": "CU",
	"SYR": "SY", "CAN": "CA", "AUS": "AU", "IND": "IN",
	"IDN": "ID", "MYS": "MY", "THA": "TH", "VNM": "VN",
	"PHL": "PH", "CHE": "CH", "SWE": "SE", "NOR": "NO",
	"FIN": "FI", "DNK": "DK", "POL": "PL", "ESP": "ES",
	"ITA": "IT", "BRA": "BR", "MEX": "MX", "TUR": "TR",
	"ARE": "AE", "ISR": "IL", "ZAF": "ZA", "NZL": "NZ",
	"IRL": "IE", "AUT": "AT", "BEL": "BE", "CZE": "CZ",
	"UKR": "UA", "ROU": "RO", "HUN": "HU", "GRC": "GR",
	"PRT": "PT", "ARG": "AR", "CHL": "CL", "COL": "CO",
	"PER": "PE", "KAZ": "KZ", "PAK": "PK", "BGD": "BD",
	"LKA": "LK", "NPL": "NP", "MMR": "MM", "KHM": "KH",
	"LAO": "LA", "BRN": "BN", "MNG": "MN", "LUX": "LU",
	"ISL": "IS", "EST": "EE", "LVA": "LV", "LTU": "LT",
	"SVK": "SK", "SVN": "SI", "HRV": "HR", "SRB": "RS",
	"BGR": "BG", "MDA": "MD", "BLR": "BY", "GEO": "GE",
	"ARM": "AM", "AZE": "AZ", "UZB": "UZ", "KGZ": "KG",
	"TJK": "TJ", "TKM": "TM", "AFG": "AF", "IRQ": "IQ",
	"SAU": "SA", "QAT": "QA", "KWT": "KW", "OMN": "OM",
	"BHR": "BH", "JOR": "JO", "LBN": "LB", "YEM": "YE",
	"EGY": "EG", "NGA": "NG", "KEN": "KE", "ETH": "ET",
	"GHA": "GH", "MAR": "MA", "DZA": "DZ", "TUN": "TN",
	"AGO": "AO", "MOZ": "MZ", "TZA": "TZ", "UGA": "UG",
	"ZMB": "ZM", "ZWE": "ZW", "CMR": "CM", "CIV": "CI",
	"SEN": "SN", "MLT": "MT", "CYP": "CY", "MCO": "MC",
	"LIE": "LI", "AND": "AD", "SMR": "SM", "VAT": "VA",
	"FRO": "FO", "GIB": "GI", "IMN": "IM", "JEY": "JE",
	"GGY": "GG", "ALB": "AL", "MKD": "MK", "MNE": "ME",
	"BIH": "BA", "XKX": "XK",
}

// normalizeRegion canonicalises a stored region value to a two-letter
// upper-case code, dropping anything else. It also guards legacy rows that
// predate ingest normalization (B3-S6).
// F1-21: recognized alpha-3 values are mapped by the shared normalizer.
func normalizeRegion(s string) string {
	return NormalizeRegion(s)
}
