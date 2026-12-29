package checker

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	nodePkg "github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/rs/zerolog/log"
)

// dispatchableNodes revalidates node servers at dispatch time (B1-2). The
// pool stores hostnames, and the external checker re-resolves them when it
// dials via mihomo, so the ingest-time DNS guard alone leaves a rebinding
// window: a name that answered public at ingest can answer reserved space
// at dial time and turn the probe into an SSRF against the NAS LAN.
// Re-running the guard here compresses that window from hours to the
// seconds between dispatch and dial; pinning the guard-approved name to a
// validated address (DispatchHost keeps the name for SNI/Host) removes the
// dial-time re-resolution on the checker dispatch paths that apply it.
//
// Literal IPs are judged directly (defense in depth for legacy rows).
// Hostnames fail closed on both guard classes, mirroring ingest: a
// "reserved" name must never be dialed, and a "failed" name is skipped for
// this round instead of collecting a failure vote during a resolver
// outage; either way the node keeps its mappings and history. An empty
// server is kept: pool nodes always carry one (nodeHash requires it), so
// empty only appears in test fixtures.
//
// The guard is a parameter so tests can classify without real DNS.
func dispatchableNodes(
	ctx context.Context,
	nodes []model.Node,
	guard func(context.Context, []string) map[string]string,
) []model.Node {
	hosts := make([]string, 0, len(nodes))
	seenHosts := make(map[string]struct{}, len(nodes))
	for _, n := range nodes {
		server := strings.TrimSpace(n.Server)
		if server == "" || net.ParseIP(server) != nil {
			continue
		}
		if _, seen := seenHosts[server]; seen {
			continue
		}
		seenHosts[server] = struct{}{}
		hosts = append(hosts, server)
	}

	classes := make(map[string]string)
	if len(hosts) > 0 {
		classes = guard(ctx, hosts)
	}
	// Pin every guard-approved hostname once, concurrently and with
	// bounded time (reaudit4 backend M1). The old per-node serial lookup
	// re-resolved shared hostnames for every node and had no timeout, so
	// a slow-but-answering resolver could eat the urgent lease before
	// dispatch even returned. Hosts not pinned within the batch budget
	// fail closed below, mirroring the guard.
	approved := make([]string, 0, len(hosts))
	for _, host := range hosts {
		if classes[host] == "" {
			approved = append(approved, host)
		}
	}
	pins := pinDispatchHosts(ctx, approved)

	out := make([]model.Node, 0, len(nodes))
	reservedLiteral, reservedHost, failedHost := 0, 0, 0
	for _, n := range nodes {
		server := strings.TrimSpace(n.Server)
		if server == "" {
			out = append(out, n)
			continue
		}
		if net.ParseIP(server) != nil {
			if nodePkg.IsUnroutableServer(server) {
				reservedLiteral++
				continue
			}
			// Dispatch the trimmed value that was validated, not the
			// raw whitespace-padded stored string.
			n.Server = server
			out = append(out, n)
			continue
		}
		switch classes[server] {
		case "reserved":
			reservedHost++
		case "failed":
			failedHost++
		default:
			pin := pins[server]
			ip, reserved, failed := pin.ip, pin.reserved, pin.failed
			if reserved {
				reservedHost++
				continue
			}
			if failed {
				failedHost++
				continue
			}
			n.DispatchHost = server
			n.Server = ip
			out = append(out, n)
		}
	}

	if dropped := reservedLiteral + reservedHost + failedHost; dropped > 0 {
		log.Warn().
			Int("reserved_literal", reservedLiteral).
			Int("reserved_host", reservedHost).
			Int("dns_failed_host", failedHost).
			Msg("checker dispatch: skipped nodes by DNS guard")
	}
	return out
}

// dispatchHostLookup is swappable so dispatch pinning tests need no real DNS.
var dispatchHostLookup = func(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, host)
}

// Pin resolution mirrors the guard's bounds (internal/node reservedHosts):
// a short per-lookup timeout, bounded workers, and an overall batch
// deadline after which unfinished hosts fail closed. Vars so tests can
// shrink them.
var (
	pinLookupTimeout = 1500 * time.Millisecond
	pinBatchTimeout  = 30 * time.Second
)

type dispatchPin struct {
	ip       string
	reserved bool
	failed   bool
}

func pinDispatchHosts(ctx context.Context, hosts []string) map[string]dispatchPin {
	out := make(map[string]dispatchPin, len(hosts))
	for _, host := range hosts {
		out[host] = dispatchPin{failed: true}
	}
	if len(hosts) == 0 {
		return out
	}
	// A resolver can outlive this call. Snapshot its dependencies before
	// starting workers so late jobs never read a subsequent batch's settings.
	lookup, timeout := dispatchHostLookup, pinLookupTimeout
	batchCtx, cancel := context.WithTimeout(ctx, pinBatchTimeout)
	defer cancel()
	type result struct {
		host string
		pin  dispatchPin
	}
	jobs := make(chan string)
	results := make(chan result, len(hosts))
	workers := min(32, len(hosts))
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		safe.Go("checker-dispatch-pin", func() {
			defer wg.Done()
			for host := range jobs {
				if batchCtx.Err() != nil {
					return
				}
				rctx, rcancel := context.WithTimeout(batchCtx, timeout)
				ip, reserved, failed := pinDispatchHostWithLookup(rctx, host, lookup)
				rcancel()
				results <- result{host, dispatchPin{ip, reserved, failed}}
			}
		})
	}
	safe.Go("checker-dispatch-pin-feed", func() {
	feed:
		for _, host := range hosts {
			select {
			case jobs <- host:
			case <-batchCtx.Done():
				break feed
			}
		}
		close(jobs)
		wg.Wait()
		close(results)
	})
	for {
		select {
		case r, ok := <-results:
			if !ok || batchCtx.Err() != nil {
				return out
			}
			out[r.host] = r.pin
		case <-batchCtx.Done():
			// Do not wait on workers (mirrors the guard): a resolver
			// that ignores ctx (cgo getaddrinfo) must not hold dispatch
			// past the batch deadline. Unfinished hosts keep their
			// fail-closed default; results is fully buffered so late
			// workers never block on send.
			return out
		}
	}
}

// pinDispatchHost resolves a guard-approved hostname and returns one routable
// address for the checker to dial. The second resolution's answers are
// re-filtered, so the pinned address itself is always validated even if DNS
// answers changed between the guard classification and this lookup.
func pinDispatchHost(ctx context.Context, host string) (ip string, reserved, failed bool) {
	return pinDispatchHostWithLookup(ctx, host, dispatchHostLookup)
}

func pinDispatchHostWithLookup(ctx context.Context, host string, lookup func(context.Context, string) ([]string, error)) (ip string, reserved, failed bool) {
	addrs, err := lookup(ctx, host)
	if err != nil || len(addrs) == 0 || ctx.Err() != nil {
		return "", false, true
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return "", false, true
	}
	sawIP := false
	for _, addr := range addrs {
		if net.ParseIP(addr) == nil {
			continue
		}
		sawIP = true
		if !nodePkg.IsUnroutableServer(addr) {
			return addr, false, false
		}
	}
	if sawIP {
		return "", true, false
	}
	return "", false, true
}

// pinRawServer rewrites a dispatched node's raw proxy map to dial the pinned
// address. Without this the external checker builds its mihomo proxy from
// raw's hostname "server" and re-resolves at dial time, bypassing the pin.
// The original hostname is backfilled into both servername and sni when the
// raw map carries neither, so TLS verification keeps its name on every
// mihomo protocol: vless/vmess read servername, while trojan/http/hysteria/
// hysteria2/tuic/anytls read only sni and would otherwise fall back to the
// pinned IP and fail certificate verification for domain nodes.
func pinRawServer(rawMap map[string]interface{}, pinnedIP, host string) {
	if rawMap == nil || host == "" {
		return
	}
	rawMap["server"] = pinnedIP
	name, _ := rawMap["servername"].(string)
	sni, _ := rawMap["sni"].(string)
	nameEmpty := strings.TrimSpace(name) == ""
	sniEmpty := strings.TrimSpace(sni) == ""
	switch {
	case nameEmpty && !sniEmpty:
		rawMap["servername"] = sni
	case !nameEmpty && sniEmpty:
		rawMap["sni"] = name
	case nameEmpty && sniEmpty:
		rawMap["servername"] = host
		rawMap["sni"] = host
	}
	// WS/HTTP transports without an explicit Host header fall back to the
	// dialed server as Host; after pinning that would send the IP to the
	// CDN edge and get the node rejected. Nodes that omit the transport's
	// opts block entirely still need the header, so synthesize the matching
	// block from network before filling headers (R14/A3-1).
	network, _ := rawMap["network"].(string)
	for _, key := range []string{"ws-opts", "http-opts"} {
		opts, _ := rawMap[key].(map[string]interface{})
		if opts == nil {
			// Other transports (tcp, or a missing network) must not gain
			// transport opts they never used (R14/A3-1).
			if (key == "ws-opts" && network != "ws") || (key == "http-opts" && network != "http") {
				continue
			}
			opts = map[string]interface{}{}
			rawMap[key] = opts
		}
		headers, _ := opts["headers"].(map[string]interface{})
		if headers == nil {
			headers = map[string]interface{}{}
			opts["headers"] = headers
		}
		// R15/A-3: an empty/whitespace Host value is not a Host header — the
		// dial would send the pinned IP (or nothing) and the CDN edge rejects
		// it. Only a non-empty value counts as present; empty variants are
		// backfilled or removed so exactly one usable Host remains.
		var hostKeys, validHostKeys []string
		for hk := range headers {
			if strings.EqualFold(hk, "host") {
				hostKeys = append(hostKeys, hk)
				if nonEmptyHostValue(headers[hk]) {
					validHostKeys = append(validHostKeys, hk)
				}
			}
		}
		if len(validHostKeys) > 0 {
			keep := ""
			for _, hk := range validHostKeys {
				if hk == "Host" {
					keep = hk
					break
				}
				if keep == "" || hk < keep {
					keep = hk
				}
			}
			for _, hk := range hostKeys {
				if hk != keep {
					delete(headers, hk)
				}
			}
			continue
		}
		target := "Host"
		for _, hk := range hostKeys {
			if hk == "Host" {
				target = hk
				break
			}
			if target == "Host" {
				target = hk
			}
		}
		headers[target] = host
		for _, hk := range hostKeys {
			if hk != target {
				delete(headers, hk)
			}
		}
	}
}

// nonEmptyHostValue reports whether a transport Host value contains a usable
// string (R15/A-3): feeds carry it as a string or a list of strings.
func nonEmptyHostValue(value interface{}) bool {
	switch value := value.(type) {
	case string:
		return strings.TrimSpace(value) != ""
	case []interface{}:
		for _, item := range value {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				return true
			}
		}
	case []string:
		for _, item := range value {
			if strings.TrimSpace(item) != "" {
				return true
			}
		}
	}
	return false
}
