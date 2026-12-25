// Package traffic polls the mihomo external-controller API to collect
// per-proxy traffic stats, then aggregates them by source.
//
// The reporter runs as a background goroutine started from main.go.
// It requires:
//   - MIHOMO_API_URL:   e.g. "http://bridge.example.invalid:9090"
//   - MIHOMO_API_SECRET: CHANGE_ME
package traffic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// normalizeProxyType folds a proxy type name to the lowercase config
// spelling the node table stores. Stock mihomo's /proxies reports
// AdapterType.String() ("Vless", "Shadowsocks", "Selector"), not the
// config name ("vless", "ss", "select"), so every comparison and key
// must pass through here or the filter treats every individual proxy
// as a group and no traffic is ever booked (R11 B-1). Unknown values
// pass through lowercased, never collapsed into a known type.
func normalizeProxyType(proxyType string) string {
	switch normalized := strings.ToLower(strings.TrimSpace(proxyType)); normalized {
	case "shadowsocks":
		return "ss"
	case "shadowsocksr":
		return "ssr"
	case "hy2":
		return "hysteria2"
	case "socks":
		return "socks5"
	default:
		return normalized
	}
}

// individualProxyTypes are the proxy types that represent individual nodes
// (not proxy groups), keyed by normalizeProxyType output. Proxy groups
// have types like "select"/"Selector", "url-test"/"URLTest", etc.
var individualProxyTypes = map[string]bool{
	"vless":     true,
	"vmess":     true,
	"ss":        true,
	"trojan":    true,
	"http":      true,
	"socks5":    true,
	"socks":     true,
	"ssh":       true,
	"naive":     true,
	"mieru":     true,
	"sudoku":    true,
	"hysteria2": true,
	"wireguard": true,
	"tuic":      true,
	"anytls":    true,
	"snell":     true,
	"hysteria":  true,
	"ssr":       true,
}

// mihomoProxy is the subset of mihomo's proxy object we care about. The
// credential fields feed the traffic key (reaudit V7): server:port:type alone
// collides for distinct nodes sharing an endpoint with different credentials.
// Stock mihomo does not emit the credential fields at all (cross-review M2),
// so they may all be empty; matching then falls back to a unique endpoint.
type mihomoProxy struct {
	Server     string `json:"server"`
	Port       int    `json:"port"`
	Type       string `json:"type"`
	Upload     int64  `json:"upload"`
	Download   int64  `json:"download"`
	UUID       string `json:"uuid"`
	Password   string `json:"password"`
	PrivateKey string `json:"private-key"`
	PSK        string `json:"psk"`
	Username   string `json:"username"`
	Key        string `json:"key"`
}

// counterBaseline is one proxy's previous-poll counters plus how many
// consecutive polls it has been absent from.
type counterBaseline struct {
	counters [2]int64
	absent   int
}

// baselineMaxAbsentPolls bounds how long a vanished proxy's baseline survives:
// one missing sample is tolerated (its pending bytes still count when it
// returns), but at this many consecutive absences the baseline is dropped —
// the old code kept every baseline forever, so a proxy reappearing after a
// mihomo restart could diff against a stale counter and fabricate a period
// (reaudit R1).
const baselineMaxAbsentPolls = 2

// mihomoProxiesResponse is the response from GET /proxies.
type mihomoProxiesResponse struct {
	Proxies map[string]mihomoProxy `json:"proxies"`
}

// Reporter polls mihomo and stores aggregated traffic per source.
type Reporter struct {
	mihomoURL  string
	secret     string
	db         *gorm.DB
	interval   time.Duration
	httpClient *http.Client

	// lastCounters holds the previous poll's upload/download per proxy key.
	// mihomo counts bytes since its own start, so a stored period is the
	// difference between two polls, never the counter itself. Baselines for
	// proxies absent from a poll age out after baselineMaxAbsentPolls.
	lastCounters map[string]counterBaseline
}

// New creates a traffic Reporter.
func New(mihomoURL, secret string, db *gorm.DB) *Reporter {
	return &Reporter{
		mihomoURL:    strings.TrimRight(mihomoURL, "/"),
		secret:       secret,
		db:           db,
		interval:     10 * time.Minute,
		httpClient:   &http.Client{Timeout: 30 * time.Second},
		lastCounters: make(map[string]counterBaseline),
	}
}

// Run starts the polling loop. It blocks until the context is cancelled.
func (r *Reporter) Run(ctx context.Context) {
	if r.mihomoURL == "" {
		log.Info().Msg("traffic reporter: MIHOMO_API_URL not set, skipping")
		return
	}
	log.Info().Str("url", r.mihomoURL).Msg("traffic reporter: starting")

	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	// Run once immediately, then on each tick.
	r.fetchAndStore(ctx)

	for {
		select {
		case <-ctx.Done():
			log.Info().Msg("traffic reporter: stopping")
			return
		case <-ticker.C:
			r.fetchAndStore(ctx)
		}
	}
}

// fetchAndStore queries mihomo for per-proxy traffic, maps proxies to
// sources via the nodes/node_sources tables, and stores aggregated stats.
func (r *Reporter) fetchAndStore(ctx context.Context) {
	proxies, err := r.fetchProxies(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("traffic reporter: failed to fetch proxies")
		return
	}
	// A 200 with no proxies at all, while baselines exist, is mihomo
	// mid-restart or mid-reload, not a successful zero-traffic sample:
	// treating it as empty would clear the stats snapshot and age every
	// baseline out, losing the bytes the proxies moved meanwhile.
	if len(proxies) == 0 && len(r.lastCounters) > 0 {
		log.Warn().Msg("traffic reporter: empty proxies response; keeping previous stats and baselines")
		return
	}

	// Baselines are computed before any database work, and first-seen
	// proxies are seeded into lastCounters immediately (R11 B-6): a
	// first sighting books no delta this poll, so seeding early changes
	// nothing on the success path, but a buildNodeMap / attribution /
	// snapshot failure later in the poll no longer discards the new
	// proxy's baseline — previously the next poll still read it as
	// first-seen and the bytes moved meanwhile were never booked.
	// Existing baselines still advance only on success, so their bytes
	// re-derive next poll instead of being lost.
	next := make(map[string][2]int64, len(proxies))
	keyByName := make(map[string]string, len(proxies))
	seenBefore := make(map[string]counterBaseline, len(r.lastCounters))
	for key, baseline := range r.lastCounters {
		seenBefore[key] = baseline
	}
	for name, proxy := range proxies {
		if !individualProxyTypes[normalizeProxyType(proxy.Type)] {
			continue // skip proxy groups
		}
		// The fingerprint field set grew (username/key), so every key
		// changed once at deploy: baselines reset for one poll, then
		// counting resumes. Accepted; the alternative is a dual-key
		// transition for a 10-minute statistic.
		key := observationKey(name, proxyKey(proxy.Server, proxy.Port, proxy.Type, proxy.fingerprint()))
		keyByName[name] = key
		next[key] = [2]int64{proxy.Upload, proxy.Download}
		if _, seen := seenBefore[key]; !seen {
			r.lastCounters[key] = counterBaseline{counters: next[key]}
		}
	}

	// Build a map of server:port:protocol:fingerprint → node ID for alive nodes,
	// plus the per-endpoint node lists the credential-less fallback needs.
	nodeMap, endpointNodes, err := r.buildNodeMap(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("traffic reporter: failed to build node map")
		return
	}

	// Deltas are computed without touching the database; the per-node
	// source attribution then runs as ONE batched query. The old
	// per-proxy Pluck turned a thousand-proxy poll into a thousand
	// round trips.
	type nodeDelta struct {
		nodeID   uuid.UUID
		key      string
		up, down int64
	}
	var deltas []nodeDelta
	nodeIDs := make([]uuid.UUID, 0, len(proxies))
	seenNode := make(map[uuid.UUID]struct{}, len(proxies))
	// Match outcomes for proxies that moved bytes: a proxy matching no node
	// used to vanish silently, which is exactly how a mihomo build that
	// omits credential fields would zero the whole attribution (M2).
	fallbackMatched, ambiguous, unmatched := 0, 0, 0
	// Proxies whose delta could not be booked this poll (no matching
	// node — e.g. temporarily alive=false, so buildNodeMap omits it —
	// or an ambiguous endpoint) keep their baseline, like matched
	// nodes without a source below: advancing it would permanently
	// skip the bytes moved while unmatched once the node returns.
	unbookedKeys := make(map[string]struct{})
	for name, proxy := range proxies {
		key, individual := keyByName[name]
		if !individual {
			continue // skip proxy groups
		}
		// Seen-ness is judged against the pre-seeding snapshot: a proxy
		// seeded above is still a first sighting and books no delta.
		last, seen := seenBefore[key]
		up, down, ok := periodBytes(seen, last.counters, proxy)
		if !ok {
			continue
		}
		nodeID, match := matchProxyNode(proxy, nodeMap, endpointNodes)
		switch match {
		case matchEndpointFallback:
			fallbackMatched++
		case matchAmbiguousEndpoint:
			ambiguous++
			unbookedKeys[key] = struct{}{}
			continue
		case matchNone:
			unmatched++
			unbookedKeys[key] = struct{}{}
			continue
		}
		deltas = append(deltas, nodeDelta{nodeID: nodeID, key: key, up: up, down: down})
		if _, dup := seenNode[nodeID]; !dup {
			seenNode[nodeID] = struct{}{}
			nodeIDs = append(nodeIDs, nodeID)
		}
	}
	if unmatched > 0 || ambiguous > 0 {
		log.Warn().
			Int("unmatched", unmatched).
			Int("ambiguous_endpoint", ambiguous).
			Int("fallback_matched", fallbackMatched).
			Msg("traffic reporter: some proxies matched no node; their bytes are unattributed")
	}

	// Attribute every delta to the node's highest-priority source in one
	// query. On failure the poll returns WITHOUT advancing the baselines, so
	// the next round re-counts the same bytes instead of losing them.
	sourceByNode := make(map[uuid.UUID][]uuid.UUID, len(nodeIDs))
	if len(nodeIDs) > 0 {
		for _, chunk := range chunkUUIDs(nodeIDs, 5000) {
			var rows []struct {
				NodeID   uuid.UUID `gorm:"column:node_id"`
				SourceID uuid.UUID `gorm:"column:source_id"`
			}
			if err := r.db.WithContext(ctx).
				Table("node_sources ns").
				Select("ns.node_id, ns.source_id").
				Joins("JOIN sources s ON s.id = ns.source_id").
				Where("ns.node_id IN ?", chunk).
				Order("s.priority DESC, s.created_at ASC, s.id ASC").
				Scan(&rows).Error; err != nil {
				log.Warn().Err(err).Msg("traffic reporter: source attribution failed")
				// Attribution must succeed for every chunk before the baseline advances.
				return
			}
			// All sources for a node stay in one chunk, preserving its source order.
			for _, row := range rows {
				sourceByNode[row.NodeID] = append(sourceByNode[row.NodeID], row.SourceID)
			}
		}
	}

	// Aggregate traffic by source. A matched node with no source row this
	// poll (its mappings were pruned between buildNodeMap and the
	// attribution query, or it is temporarily orphaned) must not consume
	// its delta: the baseline stays put so the next poll re-derives the
	// full pending period once attribution is possible again.
	trafficBySource := make(map[uuid.UUID]*model.SourceTrafficStat)
	unattributedKeys := make(map[string]struct{})
	for _, d := range deltas {
		srcs, ok := sourceByNode[d.nodeID]
		if !ok || len(srcs) == 0 {
			unattributedKeys[d.key] = struct{}{}
			continue
		}
		sid := srcs[0]
		if trafficBySource[sid] == nil {
			trafficBySource[sid] = &model.SourceTrafficStat{
				SourceID: sid,
				Upload:   0,
				Download: 0,
			}
		}
		// Period value: delta between polls, not mihomo's cumulative counter.
		trafficBySource[sid].Upload += d.up
		trafficBySource[sid].Download += d.down
	}
	if len(unattributedKeys) > 0 {
		log.Warn().Int("proxies", len(unattributedKeys)).
			Msg("traffic reporter: matched proxies have no source this poll; keeping their baselines")
		restoreUnattributedBaselines(next, r.lastCounters, unattributedKeys)
	}
	if len(unbookedKeys) > 0 {
		restoreUnattributedBaselines(next, r.lastCounters, unbookedKeys)
	}

	// An unattributed or unbooked delta means this sample is incomplete: old
	// rows may still represent pending bytes that will be re-derived once the
	// missing source mapping or dead window clears. Never wipe them wholesale.
	incomplete := len(unattributedKeys) > 0 || len(unbookedKeys) > 0
	if len(trafficBySource) == 0 {
		// Cold start or a zero-delta poll: nothing to persist, and advancing the
		// baselines loses nothing. Saving them here is what lets a freshly
		// restarted core ever begin counting — skipping the save (the round-2
		// regression) left every poll reading first sightings forever. A
		// successful empty sample also clears the previous cycle's rows, so the
		// panel stops showing traffic that is no longer flowing (audit M39); a
		// FAILED fetch returns before this point and keeps the old snapshot.
		log.Debug().Msg("traffic reporter: no traffic to store")
		if !incomplete {
			if err := r.db.WithContext(ctx).Where("1 = 1").Delete(&model.SourceTrafficStat{}).Error; err != nil {
				log.Warn().Err(err).Msg("traffic reporter: failed to clear stale stats")
			}
		}
		r.advanceBaselines(next)
		return
	}

	// Snapshot rebuild per complete cycle (audit M39): one transaction replaces
	// the table. An incomplete cycle merges instead: sources not regenerated this
	// poll keep their previous rows because their unbooked/unattributed bytes are
	// still pending and their baselines were kept. All-or-nothing on purpose — a
	// failed rebuild persists nothing and every old baseline is kept, so the next
	// poll re-counts the same deltas.
	//
	// This snapshot is intentionally separate from source_traffic_daily: the
	// latter is the airport subscription-userinfo ledger, while this is
	// mihomo bytes through this host. Mixing them would double-count.
	now := time.Now()
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if incomplete {
			covered := make([]uuid.UUID, 0, len(trafficBySource))
			for sid := range trafficBySource {
				covered = append(covered, sid)
			}
			if err := tx.Where("source_id IN ?", covered).Delete(&model.SourceTrafficStat{}).Error; err != nil {
				return err
			}
		} else if err := tx.Where("1 = 1").Delete(&model.SourceTrafficStat{}).Error; err != nil {
			return err
		}
		for _, stats := range trafficBySource {
			stats.RecordedAt = now
			if err := tx.Create(stats).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		log.Warn().Err(err).Msg("traffic reporter: snapshot rebuild failed; baselines kept")
		return
	}

	// Advance the baselines for every sampled proxy; a proxy that vanished
	// from this poll keeps its baseline for one more generation, so its
	// pending bytes survive a single missing sample — then the baseline
	// expires instead of lingering as a ghost (reaudit R1).
	r.advanceBaselines(next)

	log.Info().
		Int("sources", len(trafficBySource)).
		Msg("traffic reporter: stats stored")
}

// restoreUnattributedBaselines rolls next back to the previous counters
// for proxies whose delta could not be attributed this poll, so the bytes
// are re-derived (not lost) once a source mapping exists again.
func restoreUnattributedBaselines(next map[string][2]int64, last map[string]counterBaseline, keys map[string]struct{}) {
	for key := range keys {
		if baseline, ok := last[key]; ok {
			next[key] = baseline.counters
		}
	}
}

// periodBytes returns how much a proxy moved since the previous poll.
//
// mihomo counts bytes since its own start, so a period is the difference
// between two polls. ok is false when no period can be derived: the proxy was
// first seen now (this poll only sets its baseline), its counter went
// backwards (mihomo restarted, and the bytes since the restart are not a
// period), or it moved nothing. A restart that already exceeds the old
// counter cannot be told apart and over-counts once.
func periodBytes(seen bool, last [2]int64, proxy mihomoProxy) (up, down int64, ok bool) {
	if !seen {
		return 0, 0, false
	}
	up, down = proxy.Upload-last[0], proxy.Download-last[1]
	if up < 0 || down < 0 || up+down == 0 {
		return 0, 0, false
	}
	return up, down, true
}

// mihomoProxiesMaxBody bounds the /proxies response body (a few hundred proxy
// entries is tens of KB; 4 MiB is far above and still refuses runaways).
const mihomoProxiesMaxBody = 4 << 20

// fetchProxies queries the mihomo /proxies endpoint.
func (r *Reporter) fetchProxies(ctx context.Context) (map[string]mihomoProxy, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.mihomoURL+"/proxies", nil)
	if err != nil {
		return nil, err
	}
	if r.secret != "" {
		req.Header.Set("Authorization", "Bearer "+r.secret)
	}

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mihomo API returned %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, mihomoProxiesMaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > mihomoProxiesMaxBody {
		return nil, fmt.Errorf("mihomo /proxies body exceeds %d bytes", mihomoProxiesMaxBody)
	}
	var result mihomoProxiesResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}
	// A 200 with a missing/null "proxies" field is a STRUCTURE error, not zero
	// traffic: decoding it as an empty map would clear the snapshot and reset
	// the baselines as if nothing was flowing (P1-B 4-11/4-12).
	if result.Proxies == nil {
		return nil, fmt.Errorf("mihomo /proxies: required field \"proxies\" missing")
	}

	return result.Proxies, nil
}

// advanceBaselines folds this poll's counters into the baseline map: seen
// proxies refresh with absent=0; unseen ones age by one poll and drop out at
// baselineMaxAbsentPolls.
func (r *Reporter) advanceBaselines(next map[string][2]int64) {
	advanced := make(map[string]counterBaseline, len(r.lastCounters)+len(next))
	for key, counters := range next {
		advanced[key] = counterBaseline{counters: counters}
	}
	for key, baseline := range r.lastCounters {
		if _, seen := next[key]; seen {
			continue
		}
		baseline.absent++
		if baseline.absent >= baselineMaxAbsentPolls {
			continue
		}
		advanced[key] = baseline
	}
	r.lastCounters = advanced
}

// proxyKey identifies one proxy endpoint including its credential
// fingerprint. The protocol is normalized here so the mihomo side
// ("Shadowsocks") and the stored-node side ("ss") build the same key.
func proxyKey(server string, port int, protocol, fingerprint string) string {
	return fmt.Sprintf("%s:%d:%s:%s", server, port, normalizeProxyType(protocol), fingerprint)
}

// observationKey keeps independent mihomo proxy entries on separate counter
// baselines even when their endpoint and credentials are indistinguishable.
func observationKey(name, key string) string { return name + "\x00" + key }

// endpointKey identifies one proxy endpoint without credentials; it keys the
// fallback index used when mihomo omits credential fields. Protocol
// normalization matches proxyKey.
func endpointKey(server string, port int, protocol string) string {
	return fmt.Sprintf("%s:%d:%s", server, port, normalizeProxyType(protocol))
}

// credentialFingerprint hashes the credential fields that distinguish nodes
// sharing a server:port:type endpoint. The same field set is read from the
// mihomo proxy object and from the stored node raw, so both sides agree.
func credentialFingerprint(uuid, password, privateKey, psk, username, key string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{uuid, password, privateKey, psk, username, key}, "\x00")))
	return hex.EncodeToString(sum[:])[:16]
}

// hasCredentials reports whether mihomo emitted any credential field for
// this proxy. Stock mihomo emits none (cross-review M2), which is the only
// case the endpoint fallback may engage.
func (p mihomoProxy) hasCredentials() bool {
	return p.UUID != "" || p.Password != "" || p.PrivateKey != "" ||
		p.PSK != "" || p.Username != "" || p.Key != ""
}

func (p mihomoProxy) fingerprint() string {
	return credentialFingerprint(p.UUID, p.Password, p.PrivateKey, p.PSK, p.Username, p.Key)
}

// proxyMatch is the outcome of attributing one mihomo proxy to a node.
type proxyMatch int

const (
	matchNone proxyMatch = iota
	matchExact
	matchEndpointFallback
	matchAmbiguousEndpoint
)

// matchProxyNode attributes a mihomo proxy to a stored node. The exact key
// (endpoint + credential fingerprint) wins first. When mihomo emitted no
// credential fields at all — stock mihomo never does, and the non-stock
// build's contract is unverified (cross-review M2) — the fingerprint side
// of the key can never agree for credentialed nodes, so attribution falls
// back to the endpoint, but only when exactly one alive node sits there:
// with two or more, guessing would bill one node's bytes to another. A
// proxy that DID carry credentials never falls back; a key miss there
// means the node row is absent or its credentials rotated, and the caller
// logs it instead of misattributing.
func matchProxyNode(proxy mihomoProxy, nodeMap map[string]uuid.UUID, endpointNodes map[string][]uuid.UUID) (uuid.UUID, proxyMatch) {
	// With no credentials, exact equality is not proof of identity: a
	// credentialed sibling has the same empty mihomo fingerprint.
	if !proxy.hasCredentials() && len(endpointNodes[endpointKey(proxy.Server, proxy.Port, proxy.Type)]) > 1 {
		return uuid.Nil, matchAmbiguousEndpoint
	}
	key := proxyKey(proxy.Server, proxy.Port, proxy.Type, proxy.fingerprint())
	if nodeID, ok := nodeMap[key]; ok {
		if nodeID == uuid.Nil {
			return uuid.Nil, matchAmbiguousEndpoint
		}
		return nodeID, matchExact
	}
	if proxy.hasCredentials() {
		return uuid.Nil, matchNone
	}
	nodes := endpointNodes[endpointKey(proxy.Server, proxy.Port, proxy.Type)]
	switch len(nodes) {
	case 1:
		return nodes[0], matchEndpointFallback
	case 0:
		return uuid.Nil, matchNone
	default:
		return uuid.Nil, matchAmbiguousEndpoint
	}
}

// rawString reads a credential field from a decoded node raw; non-string
// values (rare) fall back to their default formatting so the fingerprint
// still differs between distinct credentials.
func rawString(raw map[string]any, key string) string {
	value, ok := raw[key]
	if !ok || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}

// buildNodeMap queries alive nodes and returns the exact-key map
// ("server:port:protocol:fingerprint" → node ID) plus the per-endpoint node
// lists the credential-less fallback matches against.
func (r *Reporter) buildNodeMap(ctx context.Context) (map[string]uuid.UUID, map[string][]uuid.UUID, error) {
	var nodes []model.Node
	if err := r.db.WithContext(ctx).
		Where("alive = ? AND archived_at IS NULL", true).
		Find(&nodes).Error; err != nil {
		return nil, nil, err
	}

	nodeMap := make(map[string]uuid.UUID, len(nodes))
	endpointNodes := make(map[string][]uuid.UUID, len(nodes))
	collisions := 0
	for _, n := range nodes {
		var raw map[string]any
		// A raw that fails to decode fingerprints as credential-less, matching
		// a mihomo proxy without credential fields.
		_ = json.Unmarshal([]byte(n.Raw), &raw)
		key := proxyKey(n.Server, n.Port, n.Protocol, credentialFingerprint(
			rawString(raw, "uuid"),
			rawString(raw, "password"),
			rawString(raw, "private-key"),
			rawString(raw, "psk"),
			rawString(raw, "username"),
			rawString(raw, "key"),
		))
		if _, exists := nodeMap[key]; exists {
			// A repeated full key cannot safely be attributed to either row.
			nodeMap[key] = uuid.Nil
			collisions++
		} else {
			nodeMap[key] = n.ID
		}
		endpoint := endpointKey(n.Server, n.Port, n.Protocol)
		endpointNodes[endpoint] = append(endpointNodes[endpoint], n.ID)
	}
	if collisions > 0 {
		log.Warn().Int("collisions", collisions).
			Msg("traffic reporter: duplicate full proxy keys marked ambiguous")
	}
	return nodeMap, endpointNodes, nil
}

// chunkUUIDs splits IDs so callers can bound the parameters in each query.
func chunkUUIDs(ids []uuid.UUID, batchSize int) [][]uuid.UUID {
	if len(ids) == 0 {
		return nil
	}
	if batchSize <= 0 {
		return [][]uuid.UUID{ids}
	}

	var chunks [][]uuid.UUID
	for len(ids) > batchSize {
		chunks = append(chunks, ids[:batchSize])
		ids = ids[batchSize:]
	}
	return append(chunks, ids)
}
