package entryip

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfhost"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

func coloSNIExpr(dialect string) string {
	if dialect == "sqlite" {
		return "coalesce(nullif(CASE WHEN json_valid(n.raw) THEN json_extract(n.raw, '$.servername') END, ''), nullif(CASE WHEN json_valid(n.raw) THEN json_extract(n.raw, '$.sni') END, ''))"
	}
	return "coalesce(nullif(paily_safe_jsonb(n.raw)->>'servername',''), nullif(paily_safe_jsonb(n.raw)->>'sni',''))"
}

func coloWSPathExpr(dialect string) string {
	if dialect == "sqlite" {
		return "CASE WHEN json_valid(n.raw) THEN json_extract(n.raw, '$.ws-opts.path') END"
	}
	return "paily_safe_jsonb(n.raw)->'ws-opts'->>'path'"
}

func coloIPShapeExpr(dialect string) string {
	if dialect == "sqlite" {
		return "((n.server GLOB '*.*.*.*' AND n.server NOT GLOB '*[^0-9.]*') OR n.server LIKE '%:%')"
	}
	return "(n.server ~ '^[0-9]{1,3}([.][0-9]{1,3}){3}$' OR n.server LIKE '%:%')"
}

// Cloudflare suffixes cf-ray with the IATA code of the colo that answered
// (…-HKG). For a Worker entry that colo is also where the egress leaves, so the
// suffix is the node's real exit location.
//
// traceColo (entryip.go) covers plain anycast entries: it dials port 443 with
// SNI cp.cloudflare.com and reads colo= from /cdn-cgi/trace. That does NOT work
// for the self-built relay entries, which listen on their own ports (17001,
// 22070, 5557 …) and only forward a WebSocket upgrade for our own hostname —
// port 443 on those hosts is closed. ProbeColos therefore speaks the node's own
// endpoint: its port, its SNI, and the upgrade headers.
//
// Why this exists at all: on 2026-11-26 a batch of Asian entries was labelled
// correctly only because a one-off script had refreshed entry_ips by hand an
// hour earlier. Nothing kept it fresh, so the labels would have drifted back to
// describing where each entry USED to land (2026-11-17: four of twelve mapped
// entries had moved HKG→LAX).
const (
	probeConcurrency   = 8 // DB pool is 6 connections; more just queues
	probeTimeout       = 10 * time.Second
	probeTotalBudget   = 10 * time.Minute
	probeUpsertTimeout = 5 * time.Second
)

// ProbeOptions configures ProbeColos.
type ProbeOptions struct {
	// Limit caps how many endpoints are probed in one run; 0 means no cap.
	Limit int
}

type coloEndpoint struct {
	IP   string
	Port int
	SNI  string
	Path string
}

// ProbeColos re-measures entry_ips.colo for every alive CF endpoint and
// returns how many rows it updated.
//
// Call it from a background goroutine, never from a request path: a sweep over
// the whole pool takes minutes, and an earlier inline version inside the
// checker's PostResults stretched one cycle to 41 minutes (2026-11-26).
func ProbeColos(ctx context.Context, db *gorm.DB, opt ProbeOptions) (updated int, err error) {
	// The SQL source condition and isWorkerColoTarget together apply the same
	// identity requirements as cache.isWorkerEntry: a self-built source, a
	// non-empty SNI, an IP server, and a registered node_hosts name or a
	// pages.dev/workers.dev name. Keep this check aligned with that function;
	// SNI and IP alone also match self-built VPS relays.
	//
	// Every alive CF endpoint, every run — deliberately not filtered by
	// entry_ips.measured_at. RefreshPassive rewrites that column for every entry
	// that has traffic (558 of 2789 rows in ten minutes on 2026-11-26), so an
	// entry we actively use always looks "fresh" and a staleness filter would
	// never re-probe exactly the entries whose colo can drift. The ticker is the
	// schedule; the sweep is cheap and runs off the request path.
	var hosts map[string]struct{}
	hosts, err = loadColoWorkerHosts(ctx, db)
	if err != nil {
		return 0, fmt.Errorf("entryip: colo probe worker hosts: %w", err)
	}

	sniExpr := coloSNIExpr(db.Dialector.Name())
	pathExpr := coloWSPathExpr(db.Dialector.Name())
	ipShapeExpr := coloIPShapeExpr(db.Dialector.Name())
	q := fmt.Sprintf(`
SELECT DISTINCT n.server AS ip,
       n.port AS port,
       %s AS sni,
       coalesce(nullif(%s, ''), '/') AS path
FROM nodes n
WHERE n.archived_at IS NULL
  AND n.alive
  AND %s <> ''
  AND %s
  AND EXISTS (SELECT 1 FROM node_sources ns JOIN sources s ON s.id = ns.source_id
              WHERE ns.node_id = n.id AND (s.origin = 'self-built' OR s.identifier = 'cf-apex-sub'))
ORDER BY 1`, sniExpr, pathExpr, sniExpr, ipShapeExpr)
	// No SQL LIMIT: the host-identity filter runs in Go below, and limiting
	// first let filtered-out rows consume the budget, returning fewer usable
	// targets than asked for (cross-audit X-colo). The pool is thousands of
	// rows; the limit applies after filtering.
	var eps []coloEndpoint
	if err := db.WithContext(ctx).Raw(q).Scan(&eps).Error; err != nil {
		return 0, fmt.Errorf("entryip: colo probe target query: %w", err)
	}
	for i := range eps {
		if eps[i].Path != "" && eps[i].Path[0] != '/' {
			// A ws path must begin with /; normalize legacy nodes before probing.
			eps[i].Path = "/" + eps[i].Path
		}
	}
	rawTargets := len(eps)
	eps = filterWorkerColoTargets(eps, hosts)
	if opt.Limit > 0 && len(eps) > opt.Limit {
		eps = eps[:opt.Limit]
	}
	if len(eps) == 0 {
		// Rows existed but none passed the identity filter: the worker-host
		// registry and the pool disagree, which is a configuration fault,
		// not a successful empty sweep (reaudit RA-11).
		if rawTargets > 0 {
			return 0, fmt.Errorf("entryip: colo probe: %d candidate endpoints, none matched the worker identity filter", rawTargets)
		}
		return 0, nil
	}

	ctx, cancel := context.WithTimeout(ctx, probeTotalBudget)
	defer cancel()

	var (
		mu      sync.Mutex
		reasons = map[string]int{}
		wg      sync.WaitGroup
		sem     = make(chan struct{}, probeConcurrency)
		okCount int
	)
	for _, ep := range eps {
		if ep.SNI == "" || ep.Port <= 0 {
			continue
		}
		// entry_ips is keyed by address; a hostname entry has no single colo
		// (it follows whatever edge DNS hands the caller — our own domain
		// resolved to SEA from the NAS while the checker's probe got LHR on
		// 2026-11-26). Writing one would poison the table with a value that is
		// true for exactly one resolver.
		// Normalize to the same entry_ips key RefreshPassive writes, so a
		// non-canonical server spelling does not split colo from its metrics.
		parsed := net.ParseIP(strings.TrimSpace(ep.IP))
		if parsed == nil {
			mu.Lock()
			reasons["not-ip"]++
			mu.Unlock()
			continue
		}
		ep.IP = parsed.String()
		ep := ep
		wg.Add(1)
		sem <- struct{}{}
		safe.Go("entryip-colo-worker", func() {
			defer wg.Done()
			defer func() { <-sem }()

			colo, err := probeEndpoint(ctx, ep)
			if err != nil || colo == "" {
				mu.Lock()
				reasons[classify(err)]++
				mu.Unlock()
				return
			}
			// Only colo is ours: RefreshPassive owns rtt_ms/samples/measured_at
			// on this row and never touches colo, so writing those columns here
			// would just fight it.
			uctx, ucancel := context.WithTimeout(context.WithoutCancel(ctx), probeUpsertTimeout)
			defer ucancel()
			if err := db.WithContext(uctx).Exec(`
INSERT INTO entry_ips (ip, colo, rtt_ms, success_rate, samples, source, measured_at)
VALUES (?, ?, 0, 0, 0, 'colo_probe', ?)
ON CONFLICT (ip) DO UPDATE SET colo = EXCLUDED.colo`, ep.IP, colo, time.Now()).Error; err != nil {
				mu.Lock()
				reasons["upsert"]++
				mu.Unlock()
				return
			}
			mu.Lock()
			okCount++
			mu.Unlock()
		})
	}
	wg.Wait()

	ev := log.Info().Int("targets", len(eps)).Int("updated", okCount)
	for r, n := range reasons {
		ev = ev.Str("skip_"+r, fmt.Sprint(n))
	}
	ev.Msg("entryip: colo probe finished")
	// Report cancellations and total failure as errors: "updated 0, nil error"
	// read as success and hid a probe run where every target failed (P1-B
	// 5-4/5-5). A cancelled probe says so instead of looking complete.
	if err := ctx.Err(); err != nil {
		return okCount, err
	}
	// Write failures are infrastructure failures, not per-target misses: a
	// sweep that probed fine but could not persist must not read as success
	// (audit C5).
	if n := reasons["upsert"]; n > 0 {
		return okCount, fmt.Errorf("entryip: colo probe: %d of %d colo writes failed", n, len(eps))
	}
	if okCount == 0 {
		return 0, fmt.Errorf("entryip: colo probe: all %d targets failed", len(eps))
	}
	return okCount, nil
}

func loadColoWorkerHosts(ctx context.Context, db *gorm.DB) (map[string]struct{}, error) {
	var rows []model.CFAccount
	if err := db.WithContext(ctx).Select("node_hosts").Find(&rows).Error; err != nil {
		return nil, err
	}
	hosts := make(map[string]struct{}, 8)
	for _, row := range rows {
		for _, host := range strings.Split(row.NodeHosts, ",") {
			host = strings.ToLower(strings.TrimSpace(host))
			if host != "" {
				hosts[host] = struct{}{}
			}
		}
	}
	return hosts, nil
}

func filterWorkerColoTargets(eps []coloEndpoint, hosts map[string]struct{}) []coloEndpoint {
	filtered := make([]coloEndpoint, 0, len(eps))
	for _, ep := range eps {
		if isWorkerColoTarget(ep, hosts) {
			filtered = append(filtered, ep)
		}
	}
	return filtered
}

// isWorkerColoTarget applies the shared Worker-entry identity test. The SQL
// query already restricts sources to self-built or cf-apex-sub, which is the
// selfBuilt condition cache.isWorkerEntry derives from loaded sources.
func isWorkerColoTarget(ep coloEndpoint, hosts map[string]struct{}) bool {
	return cfhost.IsWorkerEntry(ep.IP, ep.SNI, true, hosts)
}

func classify(err error) string {
	if err == nil {
		return "empty"
	}
	if errorsIsTimeout(err) {
		return "timeout"
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "no cf-ray"):
		return "no-cfray"
	case strings.Contains(s, "certificate"):
		return "cert"
	case strings.Contains(s, "refused"):
		return "refused"
	}
	return "other"
}

func errorsIsTimeout(err error) bool {
	if err == nil {
		return false
	}
	if e, ok := err.(interface{ Timeout() bool }); ok && e.Timeout() {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "deadline exceeded") || strings.Contains(s, "Client.Timeout")
}

// probeEndpoint performs the node's own WS handshake and returns the colo
// suffix of cf-ray.
//
// Certificate verification stays ON: a relay that terminates TLS cannot forge
// cf-ray for our hostname, so a decrypting middlebox cannot claim to be an edge
// in whichever colo it likes.
func probeEndpoint(ctx context.Context, ep coloEndpoint) (string, error) {
	u, err := url.Parse("https://" + ep.SNI + ep.Path)
	if err != nil {
		return "", err
	}
	addr := net.JoinHostPort(ep.IP, fmt.Sprint(ep.Port))
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: probeTimeout}).DialContext(ctx, network, addr)
		},
		TLSClientConfig:     &tls.Config{ServerName: ep.SNI, MinVersion: tls.VersionTLS12},
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: probeTimeout,
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   probeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	// Many relay entries only proxy the upgrade handshake; a bare GET would be
	// answered locally and would never reach the edge.
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString([]byte("paily-coloprobe1")))

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	// Do NOT read resp.Body here. On a 101 the transport hands back the raw
	// connection as the body, so any read blocks until the peer sends something
	// — which never comes. That single io.Copy hung every successful probe,
	// stalled wg.Wait() forever and made the whole sweep report "context
	// deadline exceeded" (2026-11-26: 96/112 "timeouts", 41-minute cycle).
	// Headers are all we need; closing the body tears the connection down.
	defer resp.Body.Close()

	ray := resp.Header.Get("cf-ray")
	if ray == "" {
		return "", fmt.Errorf("no cf-ray header (status %d)", resp.StatusCode)
	}
	i := strings.LastIndex(ray, "-")
	if i < 0 || i == len(ray)-1 {
		return "", fmt.Errorf("unparsable cf-ray %q", ray)
	}
	return strings.ToUpper(ray[i+1:]), nil
}
