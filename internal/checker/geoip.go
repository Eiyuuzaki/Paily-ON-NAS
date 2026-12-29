package checker

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// geoIPLookupBaseURL is the HTTPS GeoIP endpoint; one GET per IP:
// GET {base}/{ip} -> {"ip": "...", "location": {"country_code": "US"}}.
// The previous channel was ip-api's free batch API, which is HTTP-only
// without a paid key: a plaintext channel let a network MITM forge the
// egress country behind native_egress (audit B-M3). ipquery provides HTTPS
// without a key; its bulk endpoint is disabled, so requests are per-IP.
// The var stays swappable for tests.
var geoIPLookupBaseURL = "https://api.ipquery.io"

type geoIPLookupResponse struct {
	IP       string `json:"ip"`
	Location struct {
		CountryCode string `json:"country_code"`
	} `json:"location"`
}

// lookupGeoIPCountries keeps GeoIP best-effort while bounding load on the
// keyless endpoint (audit B-M3). Each call runs under its own sub-budget so
// a large unique-IP set cannot consume the whole checker round: on timeout
// the countries gathered so far are returned.
var geoIPLookupTimeout = time.Minute

var geoIPLookupHost = net.DefaultResolver.LookupHost

func lookupGeoIPCountries(ctx context.Context, ips []string) map[string]string {
	lookupCtx, cancel := context.WithTimeout(ctx, geoIPLookupTimeout)
	defer cancel()
	countries := make(map[string]string, len(ips))
	uniqueIPs := make([]string, 0, len(ips))
	seen := make(map[string]struct{}, len(ips))
	for _, ip := range ips {
		if net.ParseIP(ip) == nil {
			continue
		}
		if _, ok := seen[ip]; ok {
			continue
		}
		seen[ip] = struct{}{}
		uniqueIPs = append(uniqueIPs, ip)
	}

	client := &http.Client{
		Timeout: 8 * time.Second,
		// Redirects must not move trusted evidence back onto plaintext (audit B-M3).
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	var mu sync.Mutex
	const waveSize = 8
	for start := 0; start < len(uniqueIPs); start += waveSize {
		if lookupCtx.Err() != nil {
			return countries
		}
		end := start + waveSize
		if end > len(uniqueIPs) {
			end = len(uniqueIPs)
		}
		var wg sync.WaitGroup
		rateLimited := false
		for _, ip := range uniqueIPs[start:end] {
			wg.Add(1)
			// safe.Go: see reservedHosts — a worker panic skips this IP
			// instead of crashing the process (reaudit5 M1).
			safe.Go("geoip-http", func() {
				defer wg.Done()
				req, err := http.NewRequestWithContext(lookupCtx, "GET", geoIPLookupBaseURL+"/"+ip, nil)
				if err != nil {
					return
				}
				resp, err := client.Do(req)
				if err != nil {
					return
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
					if resp.StatusCode == http.StatusTooManyRequests {
						mu.Lock()
						rateLimited = true
						mu.Unlock()
					}
					return
				}
				var result geoIPLookupResponse
				if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result); err != nil {
					return
				}
				if !geoIPResponseMatchesIP(result.IP, ip) {
					return
				}
				if country := normalizeRegionValue(result.Location.CountryCode); country != "" {
					mu.Lock()
					countries[ip] = country
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if rateLimited {
			log.Warn().Msg("geoip: ipquery rate limited; skipping remaining lookups")
			return countries
		}
		if end < len(uniqueIPs) {
			select {
			case <-lookupCtx.Done():
				return countries
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	if len(uniqueIPs) > 0 && len(countries) == 0 && lookupCtx.Err() == nil {
		log.Warn().Msg("geoip: ipquery lookups returned no countries")
	}
	return countries
}

// enrichRegionGeoIP fills region for alive nodes that mihomo didn't provide a
// region for, by resolving the server address and making HTTPS GeoIP lookups.
// Mutates regionUpdates in place. Best-effort; failed lookups are skipped.
func enrichRegionGeoIP(ctx context.Context, db *gorm.DB, nodeIDs []uuid.UUID, regionUpdates map[uuid.UUID]string, regionSources map[uuid.UUID]string) {
	if len(nodeIDs) == 0 {
		return
	}
	enrichCtx, cancel := context.WithTimeout(ctx, geoIPLookupTimeout)
	defer cancel()

	need := make([]uuid.UUID, 0, len(nodeIDs))
	for _, id := range nodeIDs {
		if _, ok := regionUpdates[id]; !ok {
			need = append(need, id)
		}
	}
	if len(need) == 0 {
		return
	}

	var nodes []model.Node
	for start := 0; start < len(need); start += 500 {
		end := start + 500
		if end > len(need) {
			end = len(need)
		}
		var chunk []model.Node
		if err := db.WithContext(enrichCtx).Where("id IN ?", need[start:end]).Find(&chunk).Error; err != nil {
			return
		}
		nodes = append(nodes, chunk...)
	}

	nodeToIPs := make(map[uuid.UUID][]string, len(nodes))
	var ips []string
	seenIP := make(map[string]struct{}, len(nodes))
	recordIP := func(ip string, id uuid.UUID) {
		nodeToIPs[id] = append(nodeToIPs[id], ip)
		if _, ok := seenIP[ip]; !ok {
			seenIP[ip] = struct{}{}
			ips = append(ips, ip)
		}
	}

	hostSet := make(map[string]struct{})
	var hosts []string
	for _, n := range nodes {
		if !n.Alive || net.ParseIP(n.Server) != nil {
			continue
		}
		host := strings.ToLower(strings.TrimSpace(n.Server))
		if host == "" {
			continue
		}
		if _, ok := hostSet[host]; !ok {
			hostSet[host] = struct{}{}
			hosts = append(hosts, host)
		}
	}
	if len(hosts) > 0 {
		type resolution struct {
			host  string
			addrs []string
		}
		jobs := make(chan string)
		results := make(chan resolution, len(hosts))
		var wg sync.WaitGroup
		const dnsWorkers = 8
		for i := 0; i < dnsWorkers; i++ {
			wg.Add(1)
			safe.Go("geoip-dns", func() {
				defer wg.Done()
				for {
					select {
					case <-enrichCtx.Done():
						return
					case host, ok := <-jobs:
						if !ok {
							return
						}
						hctx, hcancel := context.WithTimeout(enrichCtx, 5*time.Second)
						addrs, err := geoIPLookupHost(hctx, host)
						hcancel()
						if err == nil {
							results <- resolution{host: host, addrs: addrs}
						}
					}
				}
			})
		}
		safe.Go("geoip-dns-feed", func() {
			defer close(jobs)
			for _, host := range hosts {
				select {
				case jobs <- host:
				case <-enrichCtx.Done():
					return
				}
			}
		})
		safe.Go("geoip-dns-close", func() {
			wg.Wait()
			close(results)
		})

		hostIPs := make(map[string][]string, len(hosts))
		// L9: observe enrichCtx while consuming. A resolver that ignores
		// cancellation (cgo getaddrinfo) otherwise wedges this recovery
		// goroutine past the enrich deadline; results is fully buffered,
		// so abandoning the range leaks nothing.
	consume:
		for {
			select {
			case <-enrichCtx.Done():
				return
			case res, ok := <-results:
				if !ok {
					break consume
				}
				hostIPs[res.host] = res.addrs
			}
		}
		for _, n := range nodes {
			if !n.Alive || net.ParseIP(n.Server) != nil {
				continue
			}
			for _, addr := range hostIPs[strings.ToLower(strings.TrimSpace(n.Server))] {
				if net.ParseIP(addr) != nil {
					recordIP(addr, n.ID)
				}
			}
		}
	}
	for _, n := range nodes {
		if n.Alive {
			if ip := net.ParseIP(n.Server); ip != nil {
				recordIP(n.Server, n.ID)
			}
		}
	}
	if len(ips) == 0 || enrichCtx.Err() != nil {
		return
	}

	ipCountries := lookupGeoIPCountries(enrichCtx, ips)
	for nodeID, nodeIPs := range nodeToIPs {
		if _, exists := regionUpdates[nodeID]; exists {
			continue
		}
		country, agrees := unanimousGeoIPCountry(nodeIPs, ipCountries)
		if agrees {
			regionUpdates[nodeID] = country
			regionSources[nodeID] = "inbound_mmdb"
		}
	}
}

// unanimousGeoIPCountry requires every address to have a vote, and every
// vote to name the same country. An address with no GeoIP result counts
// as disagreement, not as an abstention (S05-02): a partial answer must
// not pin a region the unvoted addresses might contradict.
func unanimousGeoIPCountry(ips []string, countries map[string]string) (string, bool) {
	if len(ips) == 0 {
		return "", false
	}
	country := ""
	for _, ip := range ips {
		vote := countries[ip]
		if vote == "" {
			return "", false
		}
		if country == "" {
			country = vote
		} else if country != vote {
			return "", false
		}
	}
	return country, country != ""
}

// geoIPResponseMatchesIP reports whether the provider's echoed address is
// the queried one. Comparison is on parsed addresses (F1-11): equivalent
// textual forms of one address must not reject a valid answer. An empty
// echo is accepted (the endpoint answered the per-IP path); a non-empty
// echo that does not parse is treated as a mismatch and dropped.
func geoIPResponseMatchesIP(echoed, queried string) bool {
	if echoed == "" {
		return true
	}
	a, b := net.ParseIP(echoed), net.ParseIP(queried)
	if a == nil || b == nil {
		return false
	}
	return a.Equal(b)
}
