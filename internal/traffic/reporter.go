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
	"encoding/json"
	"fmt"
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

// mihomoProxy is the subset of mihomo's proxy object we care about.
type mihomoProxy struct {
	Server   string `json:"server"`
	Port     int    `json:"port"`
	Type     string `json:"type"`
	Upload   int64  `json:"upload"`
	Download int64  `json:"download"`
}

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
	// difference between two polls, never the counter itself. The map is
	// rebuilt on every poll and holds only the proxies seen in the latest one,
	// so a churning proxy set cannot grow it without bound.
	lastCounters map[string][2]int64
}

// New creates a traffic Reporter.
func New(mihomoURL, secret string, db *gorm.DB) *Reporter {
	return &Reporter{
		mihomoURL:    strings.TrimRight(mihomoURL, "/"),
		secret:       secret,
		db:           db,
		interval:     10 * time.Minute,
		httpClient:   &http.Client{Timeout: 30 * time.Second},
		lastCounters: make(map[string][2]int64),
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

	// Build a map of server:port:protocol → node ID for alive nodes.
	nodeMap, err := r.buildNodeMap(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("traffic reporter: failed to build node map")
		return
	}

	// Aggregate traffic by source.
	trafficBySource := make(map[uuid.UUID]*model.SourceTrafficStat)

	// next is the baseline for the next poll; it replaces lastCounters below.
	next := make(map[string][2]int64, len(proxies))
	for _, proxy := range proxies {
		if !individualProxyTypes[proxy.Type] {
			continue // skip proxy groups
		}

		key := fmt.Sprintf("%s:%d:%s", proxy.Server, proxy.Port, proxy.Type)
		// Baseline for the next poll, recorded before any filtering so a proxy
		// whose node row is missing, or that moved nothing, still has one.
		last, seen := r.lastCounters[key]
		next[key] = [2]int64{proxy.Upload, proxy.Download}
		up, down, ok := periodBytes(seen, last, proxy)
		if !ok {
			continue
		}
		nodeID, ok := nodeMap[key]
		if !ok {
			continue
		}
		// Get source IDs for this node, prefer highest priority.
		var sourceIDs []uuid.UUID
		var sources []model.Source
		if err := r.db.WithContext(ctx).
			Table("node_sources ns").
			Select("ns.source_id").
			Joins("JOIN sources s ON s.id = ns.source_id").
			Where("ns.node_id = ?", nodeID).
			Pluck("ns.source_id", &sourceIDs).Error; err != nil {
			// Silent here meant the bytes of that proxy vanished from every source.
			log.Warn().Err(err).Str("node_id", nodeID.String()).Msg("traffic reporter: source lookup failed")
			continue
		}

		if len(sourceIDs) == 0 {
			continue
		}

		// If multiple sources, attribute to the highest priority one.
		if len(sourceIDs) > 1 {
			if err := r.db.WithContext(ctx).
				Where("id IN ?", sourceIDs).
				Order("priority DESC").
				Find(&sources).Error; err != nil {
				log.Warn().Err(err).Str("node_id", nodeID.String()).Msg("traffic reporter: source priority lookup failed")
				continue
			}
			if len(sources) > 0 {
				sourceIDs = sourceIDs[:0]
				sourceIDs = append(sourceIDs, sources[0].ID)
			}
		}

		for _, sid := range sourceIDs {
			if trafficBySource[sid] == nil {
				trafficBySource[sid] = &model.SourceTrafficStat{
					SourceID: sid,
					Upload:   0,
					Download: 0,
				}
			}
			// Period value: delta between polls, not mihomo's cumulative counter.
			trafficBySource[sid].Upload += up
			trafficBySource[sid].Download += down
		}
	}
	r.lastCounters = next

	if len(trafficBySource) == 0 {
		log.Debug().Msg("traffic reporter: no traffic to store")
		return
	}

	// Store stats (replace old records for this cycle).
	now := time.Now()
	for sid, stats := range trafficBySource {
		stats.RecordedAt = now

		// This snapshot is intentionally separate from source_traffic_daily: the
		// latter is the airport subscription-userinfo ledger, while this is
		// mihomo bytes through this host. Mixing them would double-count.

		// 覆写快照。Delete and Create go together: done separately, a failed
		// Create left the source with no row at all until the next poll.
		if err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("source_id = ?", sid).
				Delete(&model.SourceTrafficStat{}).Error; err != nil {
				return err
			}
			return tx.Create(stats).Error
		}); err != nil {
			log.Warn().Err(err).Str("source_id", sid.String()).Msg("traffic reporter: failed to store stat")
			continue
		}

		// Do not write source_traffic_daily here. If measured-traffic history is
		// needed later, it needs a separate ledger with a distinct meaning.
	}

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

	var result mihomoProxiesResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}

	return result.Proxies, nil
}

// buildNodeMap queries alive nodes and returns a map of
// "server:port:protocol" → node ID.
func (r *Reporter) buildNodeMap(ctx context.Context) (map[string]uuid.UUID, error) {
	var nodes []model.Node
	if err := r.db.WithContext(ctx).
		Where("alive = ?", true).
		Find(&nodes).Error; err != nil {
		return nil, err
	}

	nodeMap := make(map[string]uuid.UUID, len(nodes))
	for _, n := range nodes {
		key := fmt.Sprintf("%s:%d:%s", n.Server, n.Port, n.Protocol)
		nodeMap[key] = n.ID
	}
	return nodeMap, nil
}
