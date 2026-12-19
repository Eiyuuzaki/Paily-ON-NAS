package checker

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

type geoipEntry struct {
	Query       string `json:"query"`
	CountryCode string `json:"countryCode"`
}

// ip-api.com 免费档仅支持 HTTP，HTTPS 会返回 403；HTTPS 仅由付费档支持。
var geoIPBatchURL = "http://ip-api.com/batch?fields=query,countryCode"

// enrichRegionGeoIP fills region for alive nodes that mihomo didn't provide a
// region for, by resolving the server address and querying ip-api.com batch.
// Mutates regionUpdates in place. Best-effort; batch errors are skipped.
func enrichRegionGeoIP(ctx context.Context, db *gorm.DB, nodeIDs []uuid.UUID, regionUpdates map[uuid.UUID]string, regionSources map[uuid.UUID]string) {
	if len(nodeIDs) == 0 {
		return
	}

	// Collect nodes that lack a region
	need := make([]uuid.UUID, 0, len(nodeIDs))
	for _, id := range nodeIDs {
		if _, ok := regionUpdates[id]; !ok {
			need = append(need, id)
		}
	}
	if len(need) == 0 {
		return
	}

	// Fetch server addresses
	var nodes []model.Node
	if err := db.WithContext(ctx).Where("id IN ?", need).Find(&nodes).Error; err != nil {
		return
	}

	// Resolve hostnames → IPs. One IP can back several node rows: keep the
	// full list so every node on a shared IP is backfilled (P1-C).
	ipToNodes := make(map[string][]uuid.UUID, len(nodes))
	var ips []string
	seenIP := make(map[string]struct{}, len(nodes))
	recordIP := func(ip string, id uuid.UUID) {
		ipToNodes[ip] = append(ipToNodes[ip], id)
		if _, ok := seenIP[ip]; !ok {
			seenIP[ip] = struct{}{}
			ips = append(ips, ip)
		}
	}
	for _, n := range nodes {
		if !n.Alive {
			continue
		}
		if net.ParseIP(n.Server) != nil {
			recordIP(n.Server, n.ID)
			continue
		}
		addrs, err := net.DefaultResolver.LookupHost(ctx, n.Server)
		if err != nil || len(addrs) == 0 {
			continue
		}
		recordIP(addrs[0], n.ID)
	}
	if len(ips) == 0 {
		return
	}

	// Batch query ip-api.com (100 per request, free tier)
	client := &http.Client{Timeout: 10 * time.Second}
	batchSize := 100
	for start := 0; start < len(ips); start += batchSize {
		end := start + batchSize
		if end > len(ips) {
			end = len(ips)
		}
		batch := ips[start:end]
		body, _ := json.Marshal(batch)
		req, err := http.NewRequestWithContext(ctx, "POST",
			geoIPBatchURL,
			bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return
		}
		if resp.StatusCode != http.StatusOK {
			log.Warn().Msgf("geoip: ip-api batch returned %s; skipping batch", resp.Status)
			resp.Body.Close()
			continue
		}
		var results []geoipEntry
		err = json.NewDecoder(resp.Body).Decode(&results)
		resp.Body.Close()
		if err != nil {
			return
		}
		for _, r := range results {
			if r.CountryCode == "" {
				continue
			}
			for _, nodeID := range ipToNodes[r.Query] {
				if _, exists := regionUpdates[nodeID]; !exists {
					regionUpdates[nodeID] = r.CountryCode
					regionSources[nodeID] = "inbound_mmdb"
				}
			}
		}
		// Rate limit: ip-api free = 45 req/min
		if start+batchSize < len(ips) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(1500 * time.Millisecond):
			}
		}
	}
}
