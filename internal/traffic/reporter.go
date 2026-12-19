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

// individualProxyTypes are the proxy types that represent individual nodes
// (not proxy groups). Proxy groups have types like "select", "url-test", etc.
var individualProxyTypes = map[string]bool{
	"vless":     true,
	"vmess":     true,
	"ss":        true,
	"trojan":    true,
	"http":      true,
	"socks5":    true,
	"socks":     true,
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

	// Build a map of server:port:protocol:fingerprint → node ID for alive nodes.
	nodeMap, err := r.buildNodeMap(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("traffic reporter: failed to build node map")
		return
	}

	// Baselines and deltas are computed without touching the database; the
	// per-node source attribution then runs as ONE batched query. The old
	// per-proxy Pluck turned a thousand-proxy poll into a thousand round trips.
	next := make(map[string][2]int64, len(proxies))
	type nodeDelta struct {
		nodeID   uuid.UUID
		up, down int64
	}
	var deltas []nodeDelta
	nodeIDs := make([]uuid.UUID, 0, len(proxies))
	seenNode := make(map[uuid.UUID]struct{}, len(proxies))
	for _, proxy := range proxies {
		if !individualProxyTypes[proxy.Type] {
			continue // skip proxy groups
		}

		key := proxyKey(proxy.Server, proxy.Port, proxy.Type,
			credentialFingerprint(proxy.UUID, proxy.Password, proxy.PrivateKey, proxy.PSK))
		// Baseline for the next poll, recorded before any filtering so a proxy
		// whose node row is missing, or that moved nothing, still has one.
		last, seen := r.lastCounters[key]
		next[key] = [2]int64{proxy.Upload, proxy.Download}
		up, down, ok := periodBytes(seen, last.counters, proxy)
		if !ok {
			continue
		}
		nodeID, ok := nodeMap[key]
		if !ok {
			continue
		}
		deltas = append(deltas, nodeDelta{nodeID: nodeID, up: up, down: down})
		if _, dup := seenNode[nodeID]; !dup {
			seenNode[nodeID] = struct{}{}
			nodeIDs = append(nodeIDs, nodeID)
		}
	}

	// Attribute every delta to the node's highest-priority source in one
	// query. On failure the poll returns WITHOUT advancing the baselines, so
	// the next round re-counts the same bytes instead of losing them.
	sourceByNode := make(map[uuid.UUID][]uuid.UUID, len(nodeIDs))
	if len(nodeIDs) > 0 {
		var rows []struct {
			NodeID   uuid.UUID `gorm:"column:node_id"`
			SourceID uuid.UUID `gorm:"column:source_id"`
		}
		if err := r.db.WithContext(ctx).
			Table("node_sources ns").
			Select("ns.node_id, ns.source_id").
			Joins("JOIN sources s ON s.id = ns.source_id").
			Where("ns.node_id IN ?", nodeIDs).
			Order("s.priority DESC, s.created_at ASC, s.id ASC").
			Scan(&rows).Error; err != nil {
			log.Warn().Err(err).Msg("traffic reporter: source attribution failed")
			return
		}
		for _, row := range rows {
			sourceByNode[row.NodeID] = append(sourceByNode[row.NodeID], row.SourceID)
		}
	}

	// Aggregate traffic by source.
	trafficBySource := make(map[uuid.UUID]*model.SourceTrafficStat)
	for _, d := range deltas {
		srcs, ok := sourceByNode[d.nodeID]
		if !ok || len(srcs) == 0 {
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

	if len(trafficBySource) == 0 {
		// Cold start or a zero-delta poll: nothing to persist, and advancing the
		// baselines loses nothing. Saving them here is what lets a freshly
		// restarted core ever begin counting — skipping the save (the round-2
		// regression) left every poll reading first sightings forever. A
		// successful empty sample also clears the previous cycle's rows, so the
		// panel stops showing traffic that is no longer flowing (audit M39); a
		// FAILED fetch returns before this point and keeps the old snapshot.
		log.Debug().Msg("traffic reporter: no traffic to store")
		if err := r.db.WithContext(ctx).Where("1 = 1").Delete(&model.SourceTrafficStat{}).Error; err != nil {
			log.Warn().Err(err).Msg("traffic reporter: failed to clear stale stats")
		}
		r.advanceBaselines(next)
		return
	}

	// Snapshot rebuild per full cycle (audit M39): one transaction replaces the
	// whole table, so a source that went quiet this cycle stops showing stale
	// bytes. All-or-nothing on purpose — a failed rebuild persists nothing and
	// every old baseline is kept, so the next poll re-counts the same deltas.
	//
	// This snapshot is intentionally separate from source_traffic_daily: the
	// latter is the airport subscription-userinfo ledger, while this is
	// mihomo bytes through this host. Mixing them would double-count.
	now := time.Now()
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("1 = 1").Delete(&model.SourceTrafficStat{}).Error; err != nil {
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

// proxyKey identifies one proxy endpoint including its credential fingerprint.
func proxyKey(server string, port int, protocol, fingerprint string) string {
	return fmt.Sprintf("%s:%d:%s:%s", server, port, protocol, fingerprint)
}

// credentialFingerprint hashes the credential fields that distinguish nodes
// sharing a server:port:type endpoint. The same field set is read from the
// mihomo proxy object and from the stored node raw, so both sides agree.
func credentialFingerprint(uuid, password, privateKey, psk string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{uuid, password, privateKey, psk}, "\x00")))
	return hex.EncodeToString(sum[:])[:16]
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

// buildNodeMap queries alive nodes and returns a map of
// "server:port:protocol:fingerprint" → node ID.
func (r *Reporter) buildNodeMap(ctx context.Context) (map[string]uuid.UUID, error) {
	var nodes []model.Node
	if err := r.db.WithContext(ctx).
		Where("alive = ?", true).
		Find(&nodes).Error; err != nil {
		return nil, err
	}

	nodeMap := make(map[string]uuid.UUID, len(nodes))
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
		))
		nodeMap[key] = n.ID
	}
	return nodeMap, nil
}
