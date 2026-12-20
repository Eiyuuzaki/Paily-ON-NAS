package checker

import (
	"context"
	"net"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/google/uuid"
)

// collectEgressIPs maps node id -> measured egress IP from deep metadata.
// egress_ip is recorded by the checker's layer-egress probe; it is the real
// exit address, unlike node.Server which is the entry.
func collectEgressIPs(results []api.CheckResult) map[uuid.UUID]string {
	m := make(map[uuid.UUID]string)
	for _, r := range results {
		if r.Deep == nil || r.Deep.Metadata == nil {
			continue
		}
		v, ok := (*r.Deep.Metadata)["egress_ip"].(string)
		if !ok || v == "" || net.ParseIP(v) == nil {
			continue
		}
		m[uuid.UUID(r.NodeId)] = v
	}
	return m
}

// enrichRegionFromEgress fills region for nodes that have a measured egress IP
// but no region yet, by geo-resolving the EGRESS IP (accurate exit country).
// Runs before the entry-IP fallback so the exit country wins when available.
// Region_source is set to native_egress. Best-effort.
func enrichRegionFromEgress(ctx context.Context, egressIPs map[uuid.UUID]string, regionUpdates, regionSources map[uuid.UUID]string) {
	if len(egressIPs) == 0 {
		return
	}
	ipToNodes := make(map[string][]uuid.UUID, len(egressIPs))
	order := make([]string, 0, len(egressIPs))
	for id, ip := range egressIPs {
		if _, ok := regionUpdates[id]; ok {
			continue
		}
		if _, seen := ipToNodes[ip]; !seen {
			order = append(order, ip)
		}
		ipToNodes[ip] = append(ipToNodes[ip], id)
	}
	if len(order) == 0 {
		return
	}

	// The shared lookup applies the same normalization as every other region
	// write, so native_egress cannot bypass country handling (audit B-M3).
	countries := lookupGeoIPCountries(ctx, order)
	for ip, country := range countries {
		for _, id := range ipToNodes[ip] {
			if _, exists := regionUpdates[id]; !exists {
				regionUpdates[id] = country
				regionSources[id] = "native_egress"
			}
		}
	}
}
