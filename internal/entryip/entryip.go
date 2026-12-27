// Package entryip keeps a measured view of the Cloudflare anycast entry
// addresses this deployment uses.
//
// Two sources feed it:
//
//   - Passive: every deep check already measures the node through its entry, so
//     aggregating those results per entry IP gives a free, always-current ranking
//     of the IPs we are actually using. No extra probing.
//   - Scan: a weekly, low-concurrency sweep over candidate /24s finds entries
//     that currently land on a fast colo (HKG from this line).
//
// Rationale: of 12 previously-mapped entries re-checked on 2026-11-17, four that
// used to land HKG had drifted to LAX. Any static table goes stale, so colo is a
// measurement, not a label.
package entryip

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// coloRegion maps a CF edge colo to an ISO region code.
// A colo missing from this table makes RegionForColo return "", which makes
// overrideCFRegionFromEntryColo silently skip the node — so the label falls back
// to GeoIP instead of the measured edge. 13.233.229.128 (BOM, Mumbai) was only
// labelled IN by luck that way on 2026-11-26; the colo itself was right.
var coloRegion = map[string]string{
	"HKG": "HK", "NRT": "JP", "KIX": "JP", "ICN": "KR", "SIN": "SG",
	"TPE": "TW", "KHH": "TW", "BKK": "TH", "KUL": "MY", "SGN": "VN", "MNL": "PH",
	"HAN": "VN", "CGK": "ID", "DAC": "BD", "CMB": "LK",
	"BOM": "IN", "DEL": "IN", "MAA": "IN", "BLR": "IN", "CCU": "IN", "HYD": "IN",
	"LAX": "US", "SJC": "US", "SEA": "US", "ORD": "US", "DFW": "US",
	"IAD": "US", "EWR": "US", "ATL": "US", "MIA": "US", "SLC": "US",
	"PHX": "US", "DEN": "US", "PDX": "US", "BOS": "US", "MSP": "US",
	"CMH": "US", "SAN": "US", // Columbus, San Diego (observed landing entries 2026-12-06)
	"YYZ": "CA", "YVR": "CA", "YUL": "CA",
	"LHR": "GB", "MAN": "GB", "FRA": "DE", "AMS": "NL", "CDG": "FR",
	"MAD": "ES", "MXP": "IT", "WAW": "PL", "ARN": "SE", "HEL": "FI",
	"VIE": "AT", "ZRH": "CH", "DUB": "IE", "BRU": "BE", "IST": "TR",
	"SYD": "AU", "MEL": "AU", "AKL": "NZ",
	"GRU": "BR", "GIG": "BR", "EZE": "AR", "SCL": "CL", "BOG": "CO",
	"MEX": "MX", "JNB": "ZA", "CPT": "ZA", "LOS": "NG", "NBO": "KE",
	"DXB": "AE", "TLV": "IL", "CAI": "EG",
}

// RegionForColo converts a colo code to a region code ("" when unknown).
func RegionForColo(colo string) string { return coloRegion[strings.ToUpper(colo)] }

// RefreshPassive recomputes per-entry statistics from the most recent deep check
// of every node checked inside the window. It costs one query and never probes
// anything. Dead nodes stay in the denominator: excluding them made the
// success rate a survivor-only figure (audit 5-8).
func RefreshPassive(ctx context.Context, db *gorm.DB, window time.Duration) (int, error) {
	if window <= 0 {
		window = 6 * time.Hour
	}
	type row struct {
		Server  string
		Lat     float64
		Verdict int
	}
	var rows []row
	// Only JSON booleans are verdicts; other metadata stays unchecked
	// rather than aborting the refresh (audit2 Astra-06).
	verdict := `CASE WHEN COALESCE(CASE
                WHEN jsonb_typeof(paily_safe_jsonb(metadata) -> 'path_ok') = 'boolean'
                THEN (paily_safe_jsonb(metadata) ->> 'path_ok')::boolean
                END, true) THEN 1 ELSE 0 END`
	latest := `SELECT DISTINCT ON (n.id) n.server AS server,
           d.avg_latency_ms AS lat, d.metadata AS metadata
    FROM nodes n
    JOIN node_deep_checks d ON d.node_id = n.id
    WHERE n.archived_at IS NULL AND d.checked_at > ?
    ORDER BY n.id, d.checked_at DESC, d.id DESC`
	if db.Dialector.Name() == "sqlite" {
		verdict = `CASE WHEN COALESCE(CASE
                WHEN json_valid(metadata) THEN CASE
                    WHEN json_type(metadata, '$.path_ok') IN ('true','false')
                    THEN json_extract(metadata, '$.path_ok')
                END
                END, 1) = 1 THEN 1 ELSE 0 END`
		latest = `SELECT server, lat, metadata FROM (
        SELECT n.server AS server, d.avg_latency_ms AS lat, d.metadata AS metadata,
               ROW_NUMBER() OVER (PARTITION BY n.id ORDER BY julianday(d.checked_at) DESC, d.id DESC) AS rn
        FROM nodes n
        JOIN node_deep_checks d ON d.node_id = n.id
        WHERE n.archived_at IS NULL AND julianday(d.checked_at) > julianday(?)
    ) WHERE rn = 1`
	}
	cutoff := time.Now().UTC().Add(-window)
	err := db.WithContext(ctx).Raw(`
WITH latest AS (
    `+latest+`
)
SELECT server, lat, `+verdict+` AS verdict FROM latest`, cutoff).Scan(&rows).Error
	if err != nil {
		return 0, fmt.Errorf("entryip: aggregate: %w", err)
	}

	// Aggregate in Go: percentile_disc has no SQLite equivalent, and the
	// latest-row set is one row per node, so the Go pass is cheap. A
	// latency of 0 is a real measurement; -1 is the failure sentinel
	// (B05-01).
	type aggregate struct {
		lats    []float64
		success int
		samples int
	}
	byServer := make(map[string]*aggregate)
	for _, r := range rows {
		// Group by the normalized address, not the raw server text:
		// equivalent spellings (surrounding space, expanded IPv6,
		// IPv4-mapped form) are one entry, and splitting them made
		// each partial aggregate upsert over the same entry_ips row,
		// discarding the other spelling's samples. Hostnames are not
		// entry IPs and are skipped here as before.
		parsed := net.ParseIP(strings.TrimSpace(r.Server))
		if parsed == nil {
			continue
		}
		ip := parsed.String()
		a := byServer[ip]
		if a == nil {
			a = &aggregate{}
			byServer[ip] = a
		}
		a.samples++
		if r.Lat >= 0 && r.Verdict != 0 {
			a.success++
		}
		if r.Lat >= 0 {
			a.lats = append(a.lats, r.Lat)
		}
	}

	now := time.Now()
	entries := make([]passiveEntryRow, 0, len(byServer))
	for ip, a := range byServer {
		rttMs := sql.NullInt64{}
		if len(a.lats) > 0 {
			sort.Float64s(a.lats)
			// percentile_disc(0.5): first value whose cumulative
			// distribution reaches 0.5.
			rttMs = sql.NullInt64{Int64: int64(a.lats[(len(a.lats)-1)/2]), Valid: true}
		}
		entries = append(entries, passiveEntryRow{
			IP: ip, RTTMs: rttMs,
			Success: float64(a.success) / float64(a.samples),
			Samples: a.samples,
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].IP < entries[j].IP })
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for start := 0; start < len(entries); start += passiveUpsertBatchSize {
			end := start + passiveUpsertBatchSize
			if end > len(entries) {
				end = len(entries)
			}
			if err := upsertPassiveEntries(tx, entries[start:end], now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("entryip: passive batch upsert: %w", err)
	}
	return len(entries), nil
}

const passiveUpsertBatchSize = 200

type passiveEntryRow struct {
	IP      string
	RTTMs   sql.NullInt64
	Success float64
	Samples int
}

// upsertPassiveEntries writes one chunk of passive aggregates in at most two
// multi-row upserts: measured medians update rtt_ms (including a real 0ms
// measurement), while all-failed medians omit rtt_ms from SET so the stored
// measurement survives. Splitting by median validity keeps the per-row CASE
// semantics without per-row placeholders inside ON CONFLICT.
func upsertPassiveEntries(tx *gorm.DB, rows []passiveEntryRow, now time.Time) error {
	var validSQL, missingSQL strings.Builder
	validSQL.WriteString("INSERT INTO entry_ips (ip, colo, rtt_ms, success_rate, samples, source, measured_at) VALUES ")
	missingSQL.WriteString("INSERT INTO entry_ips (ip, colo, rtt_ms, success_rate, samples, source, measured_at) VALUES ")
	var validArgs, missingArgs []any
	firstValid, firstMissing := true, true
	for _, r := range rows {
		if r.RTTMs.Valid {
			if !firstValid {
				validSQL.WriteByte(',')
			}
			firstValid = false
			validSQL.WriteString("(?, '', ?, ?, ?, 'passive', ?)")
			validArgs = append(validArgs, r.IP, r.RTTMs.Int64, r.Success, r.Samples, now)
		} else {
			if !firstMissing {
				missingSQL.WriteByte(',')
			}
			firstMissing = false
			missingSQL.WriteString("(?, '', 0, ?, ?, 'passive', ?)")
			missingArgs = append(missingArgs, r.IP, r.Success, r.Samples, now)
		}
	}
	if len(validArgs) > 0 {
		validSQL.WriteString(`
ON CONFLICT (ip) DO UPDATE
SET rtt_ms = EXCLUDED.rtt_ms,
    success_rate = EXCLUDED.success_rate,
    samples = EXCLUDED.samples,
    measured_at = EXCLUDED.measured_at,
    source = CASE WHEN entry_ips.source = 'scan' THEN 'scan' ELSE 'passive' END`)
		if err := tx.Exec(validSQL.String(), validArgs...).Error; err != nil {
			return err
		}
	}
	if len(missingArgs) > 0 {
		missingSQL.WriteString(`
ON CONFLICT (ip) DO UPDATE
SET success_rate = EXCLUDED.success_rate,
    samples = EXCLUDED.samples,
    measured_at = EXCLUDED.measured_at,
    source = CASE WHEN entry_ips.source = 'scan' THEN 'scan' ELSE 'passive' END`)
		if err := tx.Exec(missingSQL.String(), missingArgs...).Error; err != nil {
			return err
		}
	}
	return nil
}

// upsertPassiveEntry writes one passive aggregate row for ip. The median is
// absent when every latest check in the window failed, but rtt_ms is a NOT
// NULL column, so the statement binds 0 as a placeholder and the conflict
// clause consults the explicit validity flag: a measured median (0 is a
// real sub-millisecond measurement, B05-01) updates rtt_ms, an all-failed
// window preserves the previous measurement instead of ranking a dead entry
// fastest. The CASE form is valid on both SQLite and PostgreSQL.
func upsertPassiveEntry(ctx context.Context, db *gorm.DB, ip string, rttMs sql.NullInt64, success float64, samples int, now time.Time) error {
	boundRTT := int64(0)
	if rttMs.Valid {
		boundRTT = rttMs.Int64
	}
	return db.WithContext(ctx).Exec(`
INSERT INTO entry_ips (ip, colo, rtt_ms, success_rate, samples, source, measured_at)
VALUES (?, '', ?, ?, ?, 'passive', ?)
ON CONFLICT (ip) DO UPDATE
SET rtt_ms = CASE WHEN ? THEN EXCLUDED.rtt_ms ELSE entry_ips.rtt_ms END,
    success_rate = EXCLUDED.success_rate,
    samples = EXCLUDED.samples,
    measured_at = EXCLUDED.measured_at,
    source = CASE WHEN entry_ips.source = 'scan' THEN 'scan' ELSE 'passive' END`,
		ip, boundRTT, success, samples, now, rttMs.Valid).Error
}

// ScanOptions configures a discovery sweep.
type ScanOptions struct {
	// Candidates are /24 CIDRs or plain IPs to probe.
	Candidates []string
	// Pinned entries are always probed regardless of Limit. In-use entry IPs go
	// here: they must keep a fresh colo even when the candidate sample rotates.
	Pinned      []string
	Limit       int
	Concurrency int
	MaxRTTMs    int
	// TargetColos is the set of edges worth keeping, e.g. HKG, or HKG,LAX,SJC,SEA.
	// Empty means HKG.
	TargetColos []string
	// StabilityRounds is how many serial re-probes a survivor gets, each checked
	// for its colo. Zero means defaultStabilityRounds.
	StabilityRounds int
	// VerifyLimit caps how many survivors get the serial stability pass; the sweep
	// can find hundreds and each round costs a full trace.
	VerifyLimit int
}

// defaultStabilityRounds is how many times a colo survivor is re-probed. The
// share of rounds that held the colo is recorded, not enforced; see verifyStable.
const defaultStabilityRounds = 10

// Discover probes candidate /24s, keeps the ones that answer quickly and land on
// a Cloudflare colo, and stores them. Returns how many HKG landers were seen.
func Discover(ctx context.Context, db *gorm.DB, opt ScanOptions) (found int, probed int, err error) {
	if opt.Concurrency <= 0 {
		opt.Concurrency = 16
	}
	if opt.MaxRTTMs <= 0 {
		opt.MaxRTTMs = 250
	}
	cands := opt.Candidates
	if opt.Limit > 0 && len(cands) > opt.Limit {
		day := time.Now().YearDay()
		sort.Slice(cands, func(i, j int) bool {
			return hashPair(cands[i], day) < hashPair(cands[j], day)
		})
		cands = cands[:opt.Limit]
	}

	sem := make(chan struct{}, opt.Concurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	// First DB write failure of the sweep, surfaced at the end instead of
	// silently returning success over stale or missing entry rows.
	var firstErr error
	now := time.Now()
	stats := map[string]int{}
	target := targetColoSet(opt.TargetColos)
	// Landers on a target colo, re-measured serially once the storm is over.
	var survivors []string

	all := make([]string, 0, len(cands)+len(opt.Pinned))
	all = append(all, opt.Pinned...)
	all = append(all, cands...)
	seen := map[string]bool{}
dispatch:
	for _, cidr := range all {
		// Stop dispatching on cancellation instead of queueing the whole
		// sweep behind a dead context (audit C4).
		if err := ctx.Err(); err != nil {
			break
		}
		ip := representativeIP(cidr)
		if ip == "" || seen[ip] {
			continue
		}
		seen[ip] = true
		wg.Add(1)
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Done()
			break dispatch
		}
		safe.Go("entryip-discover-worker", func() {
			defer wg.Done()
			defer func() { <-sem }()
			mu.Lock()
			probed++
			mu.Unlock()

			rtt, ok := tcpRTT(ctx, ip, opt.MaxRTTMs)
			if !ok {
				return
			}
			colo, ok := traceColo(ctx, ip)
			if !ok || colo == "" {
				return
			}
			mu.Lock()
			stats[colo]++
			if target[colo] {
				found++
				survivors = append(survivors, ip)
			}
			mu.Unlock()

			if err := db.WithContext(ctx).Exec(`
INSERT INTO entry_ips (ip, colo, scan_rtt_ms, success_rate, samples, source, measured_at)
VALUES (?, ?, ?, 0, 0, 'scan', ?)
ON CONFLICT (ip) DO UPDATE
SET colo = EXCLUDED.colo,
    scan_rtt_ms = EXCLUDED.scan_rtt_ms,
    source = 'scan',
    measured_at = EXCLUDED.measured_at`,
				ip, colo, int(rtt), now).Error; err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	// A cancelled sweep reports its partial counts WITH the cancellation, so
	// the caller cannot mistake it for a completed round (audit C4).
	if err := ctx.Err(); err != nil {
		return found, probed, err
	}

	// One measurement is not a ranking. The same address measured 2.70 s and
	// 0.14 s on consecutive probes, so a single-sample sweep can promote an
	// address that is usually slow - or one that simply failed once. Re-measure
	// the HKG survivors serially and keep the median: serial is also the only
	// honest way to time them, since concurrent probes depress the numbers they
	// are supposed to compare.
	if err := verifyStable(ctx, db, survivors, opt); err != nil {
		return found, probed, err
	}
	if err := ctx.Err(); err != nil {
		return found, probed, err
	}

	log.Info().Interface("colos", stats).Int("found_hkg", found).Int("probed", probed).Msg("entryip: discovery done")
	if firstErr != nil {
		return found, probed, fmt.Errorf("entryip: discovery write failed: %w", firstErr)
	}
	return found, probed, nil
}

// verifyStable re-probes each colo survivor serially and records how many rounds
// kept their colo. It drops nothing: every survivor keeps its row and gets its
// latency written, and success_rate carries the share of rounds held. That
// share is read by no selection today, and RefreshPassive overwrites it for
// in-use entries, so treat it as observation data, not a gate.
//
// One trace is not evidence. The same address answers from different edges as BGP
// moves: measured 2026-11-26, 103.21.244.x bounced between HKG, LAX and SJC across
// rounds (2-3 hits out of 8-12) while 104.25/104.21/172.66 answered HKG every
// time. Ranking by a single round's median latency therefore picks the flapping
// segment every time — 103.21.244.204 was the fastest single measurement of the
// whole sweep at 45.3 ms and held its colo only 2/8. Re-checked six days later the
// same split reproduced exactly (stable set 12/12, flapping set 3/12), so this is
// a property of the segment, not of one afternoon.
//
// Serial on purpose: concurrent dials compete for the same uplink, which flattens
// the very differences this is meant to expose. Rounds are spaced for the same
// reason — back-to-back probes reuse one path and agree with themselves.
func verifyStable(ctx context.Context, db *gorm.DB, cands []string, opt ScanOptions) error {
	if len(cands) == 0 {
		return ctx.Err()
	}
	rounds := opt.StabilityRounds
	if rounds <= 0 {
		rounds = defaultStabilityRounds
	}
	target := targetColoSet(opt.TargetColos)
	sort.Strings(cands)
	if opt.VerifyLimit > 0 && len(cands) > opt.VerifyLimit {
		cands = cands[:opt.VerifyLimit]
	}
	for _, ip := range cands {
		hits := 0
		for i := 0; i < rounds; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			if colo, ok := traceColo(ctx, ip); ok && target[colo] {
				hits++
			}
			// Cancellable spacing: a plain Sleep kept a cancelled sweep
			// running for candidates × rounds × 300ms (audit C4).
			select {
			case <-time.After(300 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		// Latency is measured once, after the colo rounds, and with the bare TCP
		// handshake the column is defined as — measurable once per round doubles the
		// cost for no extra information (the median of eight handshakes on one path
		// says the same thing as one).
		rtt, ok := tcpRTT(ctx, ip, 5000)
		if !ok {
			if err := ctx.Err(); err != nil {
				return err
			}
			// Never completed a handshake; leave the row alone rather than record 0 ms.
			continue
		}
		// A flapping address keeps its row — it is still a real measurement — but is
		// stamped with the share of rounds it held, so nothing downstream can mistake
		// it for a solid entry.
		if err := db.WithContext(ctx).Exec(
			"UPDATE entry_ips SET scan_rtt_ms = ?, success_rate = ?, samples = ?, measured_at = ? WHERE ip = ?",
			int(rtt), float64(hits)/float64(rounds), rounds, time.Now(), ip).Error; err != nil {
			return fmt.Errorf("entryip: verify update %s: %w", ip, err)
		}
	}
	return nil
}

// targetColoSet turns the wanted colos into a lookup set. An empty list means HKG,
// the edge this line reaches fastest.
func targetColoSet(colos []string) map[string]bool {
	out := make(map[string]bool, len(colos))
	for _, c := range colos {
		if c = strings.ToUpper(strings.TrimSpace(c)); c != "" {
			out[c] = true
		}
	}
	if len(out) == 0 {
		out["HKG"] = true
	}
	return out
}

func hashPair(s string, day int) uint32 {
	var h uint32 = 2166136261
	for _, c := range []byte(s) {
		h ^= uint32(c)
		h *= 16777619
	}
	h ^= uint32(day) * 2654435761
	return h
}

func representativeIP(cidr string) string {
	cidr = strings.TrimSpace(cidr)
	// A plain IP is used as-is (in-use entry addresses).
	if !strings.Contains(cidr, "/") {
		if a := net.ParseIP(cidr); a != nil {
			// .255 is the broadcast address and never becomes an entry. .0 IS probed:
			// Cloudflare's anycast does not reserve it, and a 2026-12-06 sweep of
			// 8192 .0/.1 addresses returned 613 HKG landers of which 306 were .0.
			// It is often slower than its neighbour (1.15 s median against 0.14-0.25 s
			// on 2026-11-21), so it usually loses on latency — but "usually" is not
			// "always", and the colo of .0 and .1 of one /24 need not agree. Filter by
			// measurement, not by address arithmetic.
			if v4 := a.To4(); v4 != nil && v4[3] == 255 {
				return ""
			}
			return a.String()
		}
		return ""
	}
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		return ""
	}
	// Pick the first host address (base+1) when it lies inside the range;
	// small ranges (/32, /127, /128) may have none, and overwriting the
	// last byte blindly probed an address outside the requested CIDR
	// (audit C9). The network address itself is always in range.
	if base := n.IP.To4(); base != nil {
		ip := make(net.IP, 4)
		copy(ip, base)
		ip[3]++
		if n.Contains(ip) {
			return ip.String()
		}
		return base.String()
	}
	// IPv6 has no /24 to expand: probe the first address the same way the IPv4
	// branch picks .1. Without this, v6 entry IPs never get a measured colo and
	// naming falls back to the name prefix (the misleading "US→HK" display).
	ip := make(net.IP, len(n.IP))
	copy(ip, n.IP)
	ip[len(ip)-1]++
	if n.Contains(ip) {
		return ip.String()
	}
	return n.IP.String()
}

func tcpRTT(ctx context.Context, ip string, maxMs int) (float64, bool) {
	d := net.Dialer{Timeout: time.Duration(maxMs) * time.Millisecond}
	t0 := time.Now()
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip, "443"))
	if err != nil {
		return 0, false
	}
	rtt := float64(time.Since(t0).Microseconds()) / 1000.0
	_ = c.Close()
	if int(rtt) > maxMs {
		return 0, false
	}
	return rtt, true
}

func traceColo(ctx context.Context, ip string) (string, bool) {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip, "443"))
		},
		TLSClientConfig:     &tls.Config{ServerName: "cp.cloudflare.com", MinVersion: tls.VersionTLS12},
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: 5 * time.Second,
	}
	cl := &http.Client{Transport: tr, Timeout: 8 * time.Second}
	req, err := http.NewRequestWithContext(ctx, "GET", "https://cp.cloudflare.com/cdn-cgi/trace", nil)
	if err != nil {
		return "", false
	}
	resp, err := cl.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(body), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "colo="); ok {
			return strings.ToUpper(strings.TrimSpace(v)), true
		}
	}
	return "", false
}
