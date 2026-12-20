// Package filter provides the expr-lang expression evaluation engine used by
// the filtering and naming subsystems.
package filter

import (
	"net"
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
		SourceIDs:      in.SourceIDs,
		Sources:        in.Sources,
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

// ApplyAIGate filters how streaming evidence is read, rather than rewriting
// historical measurement rows (P1-C). It mutates only the supplied map;
// NewNodeEnv copies its input first.
func ApplyAIGate(region string, streaming map[string]bool) {
	if streaming == nil || !streaming["access-chatgpt"] {
		return
	}
	if _, bad := unsupportedAIRegions[normalizeRegion(region)]; bad {
		streaming["access-chatgpt"] = false
	}
}

// normalizeRegion canonicalises a stored region value to a two-letter
// upper-case code, dropping anything else. It also guards legacy rows that
// predate ingest normalization (B3-S6).
func normalizeRegion(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if len(s) != 2 || s[0] < 'A' || s[0] > 'Z' || s[1] < 'A' || s[1] > 'Z' {
		return ""
	}
	return s
}
