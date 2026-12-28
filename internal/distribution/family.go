package distribution

import (
	"context"
	"errors"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	nodePkg "github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
)

// IPv4-less endpoints are useless to almost every client on this line: the
// airport nodes behind ptxlv6-*.78778m.cn only publish AAAA records, and home
// IPv6 (let alone international IPv6) is unreliable to broken. Shipping them
// produces a list where a tap on the node times out immediately, which is what
// happened on 2026-11-17 for the Singapore trojan group.
//
// Resolution is cached and only ever used to DROP a node on positive
// evidence: a lookup that succeeds with zero A records, or (B1-2) a lookup
// whose answers include a reserved address. A DNS error keeps the node, so
// a transient resolver hiccup cannot empty the pool.
type familyEntry struct {
	hasV4 bool
	// reserved reports whether any resolved address falls in reserved
	// space (B1-2): the same lookup that answers the family question also
	// feeds the rebinding guard, so a host is resolved once per TTL.
	reserved bool
	// failed records a short-lived lookup failure, not a DNS verdict (F1-15).
	failed bool
	// started is when the lookup that produced this entry began; checked is
	// when it finished. Ordering concurrent results uses started, not checked.
	started time.Time
	checked time.Time
}

// errFamilyLookupFailed is returned for a fresh negative-cache entry so
// callers keep their fail-open handling without re-resolving (F1-15).
var errFamilyLookupFailed = errors.New("distribution: cached DNS lookup failure")

// lookupIP is the resolver seam for the family/reserved checks, mirroring
// extaccess's lookupProbeHost: production uses the system resolver, tests
// stub it so no test depends on real DNS answers.
var lookupIP = net.DefaultResolver.LookupIP

var (
	familyMu    sync.Mutex
	familyCache = map[string]familyEntry{}
	// familyOrder is insertion order, for bounded eviction (audit 2-9).
	familyOrder []string
	// familyInflight singleflights concurrent lookups of the same host:
	// without it a cold-cache subscription (or several at once) resolved
	// every candidate serially and duplicated same-host lookups.
	familyInflight = map[string]*familyCall{}
	// familyPrefetchCursor rotates the attempt window when distinct
	// uncached hosts exceed the per-batch cap: always attempting the
	// same head left the tail permanently in the exhausted set
	// (fail-open, never checked) once the pool outgrew the cap.
	// Guarded by familyMu.
	familyPrefetchCursor int
)

// familyCall is one in-flight lookup shared by every waiter on its host.
type familyCall struct {
	done chan struct{}
	ent  familyEntry
	err  error
	// leaderCancelled marks a result obtained for a cancelled parent:
	// it was not stored as shared state, so waiters retry as leader
	// instead of inheriting another request's cancellation.
	leaderCancelled bool
}

const (
	familyTTL     = time.Hour
	familyTimeout = 3 * time.Second
	// familyNegativeTTL only rate-limits retries (F1-15). Verdicts stay
	// fail-open, unlike audit 2-8's hour-long cached "has IPv4" verdict:
	// a negative entry never asserts a fact, it only defers re-resolution.
	familyNegativeTTL = 30 * time.Second
	// familyMaxEntries is the hard cache capacity. Hosts come and go with
	// the pool; without a bound the map only ever grew, and the old
	// sweep-on-insert scanned the whole map under the lock on every new
	// host once past the threshold (audit 2-9).
	familyMaxEntries = 4096
	familyEvictBatch = 256
)

func familyEntryFresh(ent familyEntry, now time.Time) bool {
	ttl := familyTTL
	if ent.failed {
		ttl = familyNegativeTTL
	}
	return now.Sub(ent.checked) < ttl
}

// familyBudgetKey carries the request-scoped set of hosts prefetchFamily
// could not resolve within its batch budget (deadline or host cap). The
// candidate loops consult it through lookupFamily so an unresolved host
// fails open immediately instead of re-resolving serially per node —
// without it the batch deadline would only move the unbounded serial
// wait from prefetch into the loops that follow.
type familyBudgetKey struct{}

func familyBudgetExhausted(ctx context.Context, host string) bool {
	set, _ := ctx.Value(familyBudgetKey{}).(map[string]struct{})
	_, ok := set[host]
	return ok
}

// lookupFamily returns the cached DNS facts for a hostname (A-record
// presence and reserved-space membership). Lookup errors are cached
// briefly without asserting DNS facts (F1-15), and a result obtained
// for a cancelled parent is not shared. Concurrent lookups of the same
// host share one resolver call (singleflight).
func lookupFamily(parent context.Context, host string) (familyEntry, error) {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for {
		familyMu.Lock()
		if ent, ok := familyCache[host]; ok && familyEntryFresh(ent, time.Now()) {
			familyMu.Unlock()
			if ent.failed {
				return familyEntry{}, errFamilyLookupFailed
			}
			return ent, nil
		}
		if familyBudgetExhausted(parent, host) {
			familyMu.Unlock()
			return familyEntry{}, errFamilyLookupFailed
		}
		if call, ok := familyInflight[host]; ok {
			familyMu.Unlock()
			select {
			case <-call.done:
			case <-parent.Done():
				return familyEntry{}, parent.Err()
			}
			if call.leaderCancelled && parent.Err() == nil {
				continue
			}
			return call.ent, call.err
		}
		call := &familyCall{done: make(chan struct{})}
		familyInflight[host] = call
		familyMu.Unlock()

		// Defer the inflight cleanup: a panicking resolver must not
		// leave the call registered forever, which would wedge every
		// later lookup of this host on a done channel nobody closes.
		// Waiters are released with an error; the panic itself still
		// propagates to the leader's caller.
		ent, err := func() (ent familyEntry, err error) {
			defer func() {
				if r := recover(); r != nil {
					err = errFamilyLookupFailed
					familyMu.Lock()
					delete(familyInflight, host)
					call.err = err
					close(call.done)
					familyMu.Unlock()
					panic(r)
				}
			}()
			return lookupFamilyOnce(parent, host)
		}()

		familyMu.Lock()
		delete(familyInflight, host)
		call.ent, call.err = ent, err
		call.leaderCancelled = parent.Err() != nil
		close(call.done)
		familyMu.Unlock()
		return ent, err
	}
}

// lookupFamilyOnce performs one resolver call for a cache-missed host and
// publishes the result under the storeFamilyEntry ordering rules.
func lookupFamilyOnce(parent context.Context, host string) (familyEntry, error) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(parent, familyTimeout)
	defer cancel()
	// Look up every address and filter here: an "ip4"-only query returns an
	// error for an AAAA-only host on Go's resolver, which would be mistaken for a
	// transient failure and keep the node.
	ips, err := lookupIP(ctx, "ip", host)
	if err != nil {
		if parent.Err() == nil {
			ent := storeFamilyEntry(host, familyEntry{failed: true}, started)
			if familyEntryFresh(ent, time.Now()) && !ent.failed {
				return ent, nil
			}
		}
		return familyEntry{}, err
	}

	ent := familyEntry{}
	for _, ip := range ips {
		if ip.To4() != nil {
			ent.hasV4 = true
		}
		if nodePkg.IsUnroutableServer(ip.String()) {
			ent.reserved = true
		}
	}
	if parent.Err() != nil {
		// The caller is gone; its answer must not become shared state.
		return ent, nil
	}

	ent = storeFamilyEntry(host, ent, started)
	if !familyEntryFresh(ent, time.Now()) || ent.failed {
		return familyEntry{}, errFamilyLookupFailed
	}
	return ent, nil
}

// storeFamilyEntry publishes one lookup result. started is when that
// lookup began: a concurrent lookup that finished first already stored
// a newer verdict, and this older result — above all a failure, which
// would flip the host back to fail-open for the negative TTL despite
// positive evidence (reserved / AAAA-only) already being cached —
// must not overwrite it.
func storeFamilyEntry(host string, ent familyEntry, started time.Time) familyEntry {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	familyMu.Lock()
	defer familyMu.Unlock()

	now := time.Now()
	if existing, ok := familyCache[host]; ok {
		if ent.failed && !existing.failed && familyEntryFresh(existing, now) {
			return existing
		}
		// A success always displaces a failure entry; otherwise the
		// verdict from the later-started lookup wins.
		if !(!ent.failed && existing.failed) && existing.started.After(started) {
			return existing
		}
	}
	if _, exists := familyCache[host]; !exists && len(familyCache) >= familyMaxEntries {
		// Sweep expired entries first; only if the cache is still full of
		// fresh entries evict the oldest batch. Both passes run at most
		// once per familyEvictBatch insertions past capacity.
		order := familyOrder[:0]
		for _, h := range familyOrder {
			e, exists := familyCache[h]
			if !exists {
				continue
			}
			if !familyEntryFresh(e, now) {
				delete(familyCache, h)
				continue
			}
			order = append(order, h)
		}
		familyOrder = order
		evicted := 0
		target := familyMaxEntries - familyEvictBatch
		for len(familyCache) > target && len(familyOrder) > 0 && evicted < familyEvictBatch {
			oldest := familyOrder[0]
			familyOrder = familyOrder[1:]
			if _, exists := familyCache[oldest]; exists {
				delete(familyCache, oldest)
				evicted++
			}
		}
	}
	if _, exists := familyCache[host]; !exists {
		familyOrder = append(familyOrder, host)
	} else {
		// Refresh: move to the back so eviction tracks recency, not first
		// insertion. Refreshes happen at most once per TTL per host.
		for i, h := range familyOrder {
			if h == host {
				familyOrder = append(append(familyOrder[:i], familyOrder[i+1:]...), host)
				break
			}
		}
	}
	ent.started = started
	ent.checked = now
	familyCache[host] = ent
	return ent
}

// hasIPv4 reports whether a domain server publishes an A record.
func hasIPv4(parent context.Context, host string) bool {
	ent, err := lookupFamily(parent, host)
	if err != nil {
		// Fail open for this request only. Caching the failure as a
		// confirmed "has IPv4" for an hour let one cancelled request
		// disable the check for every later request (audit 2-8).
		return true
	}
	return ent.hasV4
}

// resolvesToReserved reports whether a server is known to sit in reserved
// address space: a reserved literal IP, or a hostname whose current
// resolution includes a reserved address (mixed answers fail closed for
// that host, like the extaccess probe guard). It is the distribution-side
// half of the B1-2 rebinding guard: clients dial the shipped hostname on
// their own networks, so a name that rebinds after ingest must stop being
// shipped. DNS errors fail open — distribution drops only on positive
// evidence, mirroring reachableByFamily, so a resolver hiccup cannot
// empty subscriptions.
func resolvesToReserved(ctx context.Context, server string) bool {
	server = strings.TrimSpace(server)
	if server == "" {
		return false
	}
	if net.ParseIP(server) != nil {
		return nodePkg.IsUnroutableServer(server)
	}
	ent, err := lookupFamily(ctx, server)
	return err == nil && ent.reserved
}

// familyPrefetchWorkers bounds parallel DNS resolution during prefetch:
// enough to collapse a cold-cache candidate sweep from serial timeouts to
// a few rounds, small enough not to stampede the resolver.
const familyPrefetchWorkers = 16

const (
	// familyPrefetchTimeout bounds the whole prefetch batch. Without it a
	// cold cache plus a failing resolver held the subscription request
	// for ceil(N/16)*familyTimeout with zero bytes sent (N=500 ≈ 96s).
	// Ingest's equivalent batch budget is 30s (node.dnsBatchTimeout),
	// but that runs in the background; a subscription is foreground, so
	// the batch gets 10s and the remainder fails open (below).
	familyPrefetchTimeout = 10 * time.Second
	// familyPrefetchMaxHosts caps distinct uncached hostnames resolved
	// per batch, aligned with ingest's dnsMaxHosts and with the cache
	// capacity: resolving more than the cache holds only evicts verdicts
	// the candidate loops are about to read.
	familyPrefetchMaxHosts = 4096
)

// prefetchFamily resolves distinct hostnames in servers with bounded
// concurrency, warming the cache so the candidate loops that follow read
// verdicts instead of resolving serially. IP literals and blanks need no
// lookup; duplicates and hosts with a fresh cache entry resolve zero
// times and do not count against the host cap.
//
// The batch is bounded by familyPrefetchTimeout and
// familyPrefetchMaxHosts. Hosts the budget did not cover — still queued
// at the deadline, in flight when it fired, beyond the cap, or evicted
// from the cache by later insertions — are returned in a request-scoped
// exhausted set on the returned context: lookupFamily then fails open
// for them at once (the same verdict a DNS error produces) instead of
// the candidate loops re-resolving them serially and recreating the
// unbounded wait the deadline just removed. Callers must pass the
// returned context to those loops. Unresolved hosts are also seeded
// into the negative cache (as many as fit without evicting live
// verdicts), so the next subscription inside the negative TTL skips
// straight to fail-open instead of paying the deadline again; a
// cancelled parent (client gone) seeds nothing.
func prefetchFamily(ctx context.Context, servers []string) context.Context {
	return prefetchFamilyWithLimits(ctx, servers, familyPrefetchTimeout, familyPrefetchMaxHosts)
}

func prefetchFamilyWithLimits(ctx context.Context, servers []string, timeout time.Duration, maxHosts int) context.Context {
	seen := make(map[string]struct{}, len(servers))
	hosts := make([]string, 0, len(servers))
	for _, server := range servers {
		host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(server), "."))
		if host == "" || net.ParseIP(host) != nil {
			continue
		}
		if _, dup := seen[host]; dup {
			continue
		}
		seen[host] = struct{}{}
		hosts = append(hosts, host)
	}
	if len(hosts) == 0 {
		return ctx
	}
	// Only hosts without a fresh verdict need the resolver; cached hosts
	// must not eat the cap (a warm 5000-host pool would otherwise starve
	// its uncached tail every round and never converge).
	now := time.Now()
	pending := hosts[:0]
	familyMu.Lock()
	for _, host := range hosts {
		if ent, ok := familyCache[host]; ok && familyEntryFresh(ent, now) {
			continue
		}
		pending = append(pending, host)
	}
	familyMu.Unlock()
	hosts = pending
	if len(hosts) == 0 {
		return ctx
	}
	attempt := hosts
	if len(attempt) > maxHosts {
		// Rotate the window across batches so the tail is attempted
		// on a later round instead of failing open forever.
		familyMu.Lock()
		start := familyPrefetchCursor % len(hosts)
		familyPrefetchCursor = start + maxHosts
		familyMu.Unlock()
		attempt = make([]string, 0, maxHosts)
		attempt = append(attempt, hosts[start:]...)
		attempt = append(attempt, hosts[:start]...)
		attempt = attempt[:maxHosts]
	}

	started := time.Now()
	batchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	workers := familyPrefetchWorkers
	if len(attempt) < workers {
		workers = len(attempt)
	}
	jobs := make(chan string)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		// safe.Go, not a bare goroutine (reaudit4 backend M2):
		// lookupFamily deliberately re-panics after cleaning its
		// singleflight slot, and an unrecovered panic in a prefetch
		// worker would terminate the whole process. The deferred
		// wg.Done still runs while the panic unwinds to safe.Go's
		// recover, so the bounded wait below cannot hang on it.
		safe.Go("family-prefetch", func() {
			defer wg.Done()
			for host := range jobs {
				_, _ = lookupFamily(batchCtx, host)
			}
		})
	}
feed:
	for _, host := range attempt {
		select {
		case jobs <- host:
		case <-batchCtx.Done():
			break feed
		}
	}
	close(jobs)
	// Bound the wait as well as the batch: a resolver that ignores ctx
	// (cgo getaddrinfo) would otherwise hold wg.Wait past the deadline
	// indefinitely. Workers still stuck after a short drain grace are
	// left to finish in the background; their late verdicts publish
	// through storeFamilyEntry's ordering, which keeps a real verdict
	// over the negative placeholder seeded below.
	waitDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-batchCtx.Done():
		select {
		case <-waitDone:
		case <-time.After(familyPrefetchWaitGrace):
		}
	}

	// Whatever still lacks a fresh verdict is budget-exhausted for this
	// request: queued, in flight at the deadline, beyond the cap, or
	// evicted by a later insertion in this same batch.
	now = time.Now()
	exhausted := make(map[string]struct{})
	familyMu.Lock()
	for _, host := range hosts {
		if ent, ok := familyCache[host]; !ok || !familyEntryFresh(ent, now) {
			exhausted[host] = struct{}{}
		}
	}
	familyMu.Unlock()
	if len(exhausted) == 0 {
		return ctx
	}
	if ctx.Err() == nil {
		seedFamilyNegativeCache(exhausted, started)
	}
	return context.WithValue(ctx, familyBudgetKey{}, exhausted)
}

// familyPrefetchWaitGrace is how long prefetch waits for workers to
// drain after the batch deadline before returning anyway.
const familyPrefetchWaitGrace = 250 * time.Millisecond

// seedFamilyNegativeCache seeds exhausted hosts into the negative cache
// (fail-open, 30s) so the next request does not pay the batch deadline
// again for the same hosts. The whole seed runs under familyMu: the
// previous room check and the per-host stores were separate critical
// sections, so two concurrent prefetches could each seed up to the same
// room and together overflow the cache, evicting live verdicts.
//
// Seeding is a subset operation, not all-or-nothing, and room counts
// what actually blocks insertion: expired entries are swept first and
// an exhausted host replacing its own expired entry needs no room.
// The old all-or-nothing check against 4096-len(cache) never seeded
// once the cache held 4096 mostly-expired entries, so every round
// paid the full deadline and advanced only a few dozen hosts. A fresh
// real verdict is never displaced (started predates any concurrent
// lookup), and no fresh entry is ever evicted to make room.
func seedFamilyNegativeCache(exhausted map[string]struct{}, started time.Time) {
	hosts := make([]string, 0, len(exhausted))
	for host := range exhausted {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)

	familyMu.Lock()
	defer familyMu.Unlock()
	now := time.Now()
	// Sweep expired entries outside the exhausted set: they are dead
	// weight the room calculation must not count. Exhausted hosts keep
	// their slot for in-place replacement below.
	for host, ent := range familyCache {
		if _, keep := exhausted[host]; !keep && !familyEntryFresh(ent, now) {
			delete(familyCache, host)
		}
	}
	// Drop swept hosts from the eviction order too, or it grows by a
	// stale entry per swept host per round.
	order := familyOrder[:0]
	for _, host := range familyOrder {
		if _, ok := familyCache[host]; ok {
			order = append(order, host)
		}
	}
	familyOrder = order
	for _, host := range hosts {
		if existing, ok := familyCache[host]; ok {
			if familyEntryFresh(existing, now) &&
				(!existing.failed || existing.started.After(started)) {
				continue
			}
		} else if len(familyCache) >= familyMaxEntries {
			// Full of fresh verdicts: seed the subset that fit and
			// stop; the rest fail open through the exhausted set.
			continue
		}
		if _, exists := familyCache[host]; !exists {
			familyOrder = append(familyOrder, host)
		} else {
			for i, h := range familyOrder {
				if h == host {
					familyOrder = append(append(familyOrder[:i], familyOrder[i+1:]...), host)
					break
				}
			}
		}
		familyCache[host] = familyEntry{failed: true, started: started, checked: now}
	}
}

// reachableByFamily reports whether the node's endpoint can be dialled over IPv4.
func reachableByFamily(ctx context.Context, server string) bool {
	if server == "" {
		return true
	}
	if ip := net.ParseIP(server); ip != nil {
		// An IPv6 literal has no A record to find: it is exactly the
		// IPv4-less endpoint this filter exists to drop (audit 2-7).
		return ip.To4() != nil
	}
	return hasIPv4(ctx, server)
}
