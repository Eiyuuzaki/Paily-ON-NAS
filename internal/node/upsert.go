package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/Eiyuuzaki/paily-on-nas/internal/sourcelock"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// errNodeRetired marks an archived tombstone hash (F1-16): the node was
// deliberately retired and must not be refreshed or re-mapped.
var errNodeRetired = errors.New("node upsert: node hash is retired (archived tombstone)")

// UpsertService implements fetcher.NodeUpsertPort.
type UpsertService struct {
	db *gorm.DB
}

// NewUpsertService creates a new UpsertService.
func NewUpsertService(db *gorm.DB) *UpsertService {
	return &UpsertService{db: db}
}

// ensureMappingAfterConflict adopts a node inserted by a concurrent writer.
// It is only called after a transaction rolled back on the hash unique index,
// so the winning row already exists and must be re-read in a fresh transaction;
// without this the loser of the race silently loses its source mapping.
func (u *UpsertService) ensureMappingAfterConflict(ctx context.Context, sourceID uuid.UUID, hash string) (uuid.UUID, error) {
	var nodeID uuid.UUID
	err := u.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing model.Node
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			lock = lock.Clauses(clause.Locking{Strength: "KEY SHARE"})
		}
		if err := lock.Select("id", "archived_at").Where("hash = ?", hash).First(&existing).Error; err != nil {
			return err
		}
		if existing.ArchivedAt != nil {
			return errNodeRetired
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&model.NodeSource{NodeID: existing.ID, SourceID: sourceID, CreatedAt: time.Now()}).Error; err != nil {
			return err
		}
		nodeID = existing.ID
		return nil
	})
	if err != nil {
		return uuid.Nil, err
	}
	return nodeID, nil
}

// UpsertFromFetchResult processes a fetch result:
//   - failure       → no-op (existing nodes are preserved)
//   - success+empty → clear all source mappings, delete orphaned nodes
//   - success+nodes → upsert nodes/mappings, clean up stale mappings + orphans
//
// Dead sources are silently skipped so that an in-flight fetch result (submitted
// after checker already condemned the source) cannot resurrect zombie nodes that
// would otherwise never be cleaned up (CheckNodeDead short-circuits on dead sources).
// The per-source lock (sourcelock) is shared with MarkDeadAndClean and
// RemoveSourceMappings so an upsert cannot write fresh mappings for a source
// that was just condemned and cleaned (round 4 P0-2 / 1-2).
func (u *UpsertService) UpsertFromFetchResult(
	ctx context.Context,
	sourceID uuid.UUID,
	success bool,
	nodes []json.RawMessage,
) error {
	if !success {
		return nil
	}
	unlock := sourcelock.Lock(sourceID)
	defer unlock()

	// Guard: if this source is already dead, reject the submission so that
	// in-flight fetcher results cannot re-create node mappings for a condemned
	// source.  Those mappings would become permanent zombies because
	// CheckNodeDead returns false early for dead sources.
	var src model.Source
	if err := u.db.WithContext(ctx).Select("status", "priority").First(&src, "id = ?", sourceID).Error; err != nil {
		return fmt.Errorf("node upsert: read source: %w", err)
	}
	if src.Status != "active" {
		return nil
	}

	if len(nodes) == 0 {
		return removeSourceMappings(ctx, u.db, sourceID)
	}

	// Parse every node exactly once. The hostname guard below and the ingest
	// loop MUST read the server from the same parsed map: a struct-based
	// pre-scan matches JSON keys case-insensitively while the ingest map lookup
	// is case-sensitive, so a feed carrying both "server" and "Server" could
	// aim the guard at the public name while the ingest stored the private one.
	type parsedFields struct {
		fields map[string]interface{}
	}
	parsed := make([]parsedFields, 0, len(nodes))
	for _, raw := range nodes {
		var fields map[string]interface{}
		if err := json.Unmarshal(raw, &fields); err != nil {
			log.Warn().Err(err).Msg("node upsert: skipping unparseable node")
			continue
		}
		parsed = append(parsed, parsedFields{fields: fields})
	}

	// Hostname servers get the same reserved-range gate that literal IPs have
	// via isUnroutableServer below: a feed can point a legal-looking name at
	// loopback, RFC1918 or CGNAT space, and the probe would turn whatever
	// answers there into a distributed "node". Names are resolved once per
	// batch with bounded workers and a short per-name timeout; resolution
	// failures fail closed — the source re-feeds the node on its next pull,
	// while a name that does resolve into reserved space is skipped before it
	// can reach the probe queue.
	var reserved map[string]string
	{
		var hosts []string
		seenHost := make(map[string]struct{})
		for _, p := range parsed {
			s := strings.TrimSpace(strField(p.fields, "server"))
			if s == "" || net.ParseIP(s) != nil {
				continue
			}
			if _, dup := seenHost[s]; dup {
				continue
			}
			seenHost[s] = struct{}{}
			hosts = append(hosts, s)
		}
		reserved = reservedHosts(ctx, hosts)
	}

	// Build incoming nodes from the same parsed fields.
	incoming := make([]parsedNode, 0, len(parsed))
	skippedReserved, skippedFailed, skippedIncomplete := 0, 0, 0
	for _, p := range parsed {
		fields := p.fields
		proto := strings.ToLower(strField(fields, "type"))
		// The guard resolved the trimmed name, so the ingest must store
		// and hash the same trimmed value: a whitespace-wrapped variant
		// would read as a different node and slip the reserved-space gate
		// (round 3 finding N1).
		srv := strings.TrimSpace(strField(fields, "server"))
		if _, has := fields["server"]; has {
			fields["server"] = srv
		}
		// A server in a reserved range cannot be dialled by anyone, ever.
		// Such entries are junk in the source feed, not candidate nodes:
		// keeping them spends probe budget forever, pollutes the alive ratio,
		// and cannot be rescued by any amount of retesting. Domains and
		// ordinary addresses pass through untouched.
		if IsUnroutableServer(srv) {
			log.Warn().Str("server", srv).Msg("node upsert: skipping server in reserved range")
			skippedReserved++
			continue
		}
		if reserved[srv] != "" {
			log.Warn().Str("server", srv).Str("class", reserved[srv]).Msg("node upsert: skipping hostname refused by the DNS guard")
			if reserved[srv] == "failed" {
				skippedFailed++
			} else {
				skippedReserved++
			}
			continue
		}
		hash := nodeHash(fields)
		if hash == "" {
			log.Warn().Msg("node upsert: skipping node with incomplete identity")
			skippedIncomplete++
			continue
		}
		auth := normalizeCredential(nodeAuth(proto, fields))
		compact, _ := json.Marshal(fields)
		incoming = append(incoming, parsedNode{
			hash:     hash,
			protocol: proto,
			server:   srv,
			port:     clashPort(fields),
			password: auth,
			rawJSON:  compact,
		})
	}

	// ── Ingress gate (B) ────────────────────────────────────────────────
	// Free sources re-publish the same dead endpoints every round. Without a
	// gate the pool grows without bound and the checker spends most of its
	// budget re-probing nodes that have never once succeeded.
	if len(incoming) == 0 {
		if skippedReserved > 0 && skippedFailed == 0 && skippedIncomplete == 0 {
			// Every entry was refused because its address is reserved space —
			// the feed now publishes junk only. Treat it like an empty snapshot
			// and prune this source's old mappings instead of erroring, which
			// left them in place forever (round 4 P0-2 F2).
			log.Warn().
				Int("skipped_reserved", skippedReserved).
				Int("skipped_incomplete", skippedIncomplete).
				Msg("node upsert: every entry refused as reserved; pruning old mappings")
			return removeSourceMappings(ctx, u.db, sourceID)
		}
		return errors.New("node upsert: no usable entries in non-empty snapshot")
	}
	incoming, err := u.gateIncoming(ctx, sourceID, src.Priority, incoming)
	if err != nil {
		return err
	}

	// Load existing mappings for this source, with each node's dial host so the
	// prune pass can tell "the feed dropped it" from "DNS failed this round"
	// (round 3 finding N2: a transient resolver outage must not delete a node's
	// mapping and history). The write path keeps n.server in sync with
	// raw.server, so read the column instead of casting historical raw JSON
	// (one malformed legacy row used to fail the whole source upsert, B1-1).
	var oldMappings []struct {
		NodeID uuid.UUID `gorm:"column:node_id"`
		Host   string    `gorm:"column:host"`
	}
	if err := u.db.WithContext(ctx).Raw(`
		SELECT ns.node_id, n.server AS host
		FROM node_sources ns JOIN nodes n ON n.id = ns.node_id
		WHERE ns.source_id = ?`, sourceID).Scan(&oldMappings).Error; err != nil {
		return fmt.Errorf("node upsert: load old mappings: %w", err)
	}

	if len(incoming) == 0 {
		// The gate ate every entry in this snapshot (endpoint pressure, per-path
		// quota). Pruning here would wipe the source's mappings over nodes the
		// feed still publishes — a credential rotation at a saturated endpoint
		// would zero the source until its next pull re-feeds the nodes. Keep the
		// old mappings; a feed whose entries genuinely vanish prunes when a
		// snapshot that passes the gate arrives.
		log.Warn().Int("snapshot", len(parsed)).Int("kept_mappings", len(oldMappings)).
			Msg("node upsert: gate rejected every entry; keeping existing mappings")
		return nil
	}

	// Upsert each incoming node.
	// Each node is handled inside a transaction so the SELECT-then-INSERT is
	// atomic: concurrent callers that share a node cannot both take the "insert
	// new node" branch, preventing a lost NodeSource mapping when the second
	// INSERT fails with a UNIQUE constraint violation.
	newNodeIDs := make(map[uuid.UUID]struct{}, len(incoming))
	for _, p := range incoming {
		nodeID, err := u.upsertOne(ctx, sourceID, p)
		if err != nil {
			if errors.Is(err, errNodeRetired) {
				// Archived between the gate and this write (F1-16):
				// the tombstone must not be refreshed or re-mapped.
				// Skipping leaves any old mapping to the stale pass.
				log.Info().Str("hash", p.hash).Msg("node upsert: skipping node retired during ingest")
				continue
			}
			// Two sources can introduce the same new node at the same time. The
			// loser hits the hash unique index and its whole transaction rolls
			// back, so adopt the winner in a fresh transaction instead of
			// dropping the mapping entirely.
			// With TranslateError enabled, duplicate key errors from PostgreSQL
			// and SQLite are normalized to gorm.ErrDuplicatedKey. Keep the
			// SQLState check for drivers that return an untranslated PostgreSQL
			// error.
			var state interface{ SQLState() string }
			if !errors.Is(err, gorm.ErrDuplicatedKey) && !(errors.As(err, &state) && state.SQLState() == "23505") {
				return fmt.Errorf("node upsert: preserving old mappings after write failure: %w", err)
			}
			id, cerr := u.ensureMappingAfterConflict(ctx, sourceID, p.hash)
			if errors.Is(cerr, errNodeRetired) {
				// F1-16: the concurrent winner is already an archived
				// tombstone; do not attach a mapping to it.
				log.Info().Str("hash", p.hash).Msg("node upsert: skipping node retired during ingest")
				continue
			}
			if cerr != nil {
				return fmt.Errorf("node upsert: could not adopt concurrent insert: %w", cerr)
			}
			newNodeIDs[id] = struct{}{}
			continue
		}
		newNodeIDs[nodeID] = struct{}{}
	}

	// Prune only after every upsert succeeded. A failed prune must also be
	// retryable: never leave a detached node with partially deleted history.
	//
	// A stale candidate whose dial host failed DNS this round is NOT pruned:
	// the guard skipped it for a transient reason, and deleting its mapping
	// (and, once orphaned, its whole check history) would cost the node its
	// accumulated measurements for a resolver hiccup. Reserved-resolving and
	// feed-absent nodes prune as before.
	stale := make([]model.NodeSource, 0, len(oldMappings))
	for _, m := range oldMappings {
		if _, ok := newNodeIDs[m.NodeID]; !ok {
			if reserved[strings.TrimSpace(m.Host)] == "failed" {
				log.Info().Str("host", m.Host).Msg("node upsert: keeping mapping of DNS-failed node for retry")
				continue
			}
			stale = append(stale, model.NodeSource{NodeID: m.NodeID, SourceID: sourceID})
		}
	}
	if len(stale) == 0 {
		return nil
	}
	return u.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return pruneMappings(tx, stale) })
}

func removeSourceMappings(ctx context.Context, db *gorm.DB, sourceID uuid.UUID) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var mappings []model.NodeSource
		if err := tx.Where("source_id = ?", sourceID).Find(&mappings).Error; err != nil {
			return err
		}
		return pruneMappings(tx, mappings)
	})
}

func pruneMappings(tx *gorm.DB, mappings []model.NodeSource) error {
	// Keep node row locks in one global order when several mappings are
	// pruned in one transaction. This matches persistRound's multi-node lock
	// order and prevents a cross-node deadlock (Astra-05).
	ordered := append([]model.NodeSource(nil), mappings...)
	sort.Slice(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		if left.NodeID.String() == right.NodeID.String() {
			return left.SourceID.String() < right.SourceID.String()
		}
		return left.NodeID.String() < right.NodeID.String()
	})

	for _, m := range ordered {
		result := tx.Delete(&model.NodeSource{}, "node_id = ? AND source_id = ?", m.NodeID, m.SourceID)
		if result.Error != nil {
			return fmt.Errorf("delete source mapping: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			continue
		}
		// B-M1: archived nodes are hash-blocking tombstones. The archived_at
		// guard keeps physical deletion from releasing that hash and starting
		// a re-ingestion loop; node_sources mapping cleanup remains independent.
		orphan := tx.Exec("DELETE FROM nodes WHERE id = ? AND archived_at IS NULL AND NOT EXISTS (SELECT 1 FROM node_sources WHERE node_id = ?)", m.NodeID, m.NodeID)
		if orphan.Error != nil {
			return fmt.Errorf("delete orphan: %w", orphan.Error)
		}
		if orphan.RowsAffected == 0 {
			continue
		}
		for _, table := range []any{&model.NodeInitialCheck{}, &model.NodeDeepCheck{}, &model.NodeTagScore{}, &model.NodeTimeHealth{}, &model.UrgentCheck{}} {
			if err := tx.Delete(table, "node_id = ?", m.NodeID).Error; err != nil {
				return fmt.Errorf("delete orphan history: %w", err)
			}
		}
	}
	return nil
}

// upsertOne performs one node refresh and mapping write in one transaction.
// The parent row is locked before updating it so node deletion cannot
// interleave between the refresh and mapping insert (Astra-05).
func (u *UpsertService) upsertOne(ctx context.Context, sourceID uuid.UUID, p parsedNode) (uuid.UUID, error) {
	var nodeID uuid.UUID
	err := u.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		createNode := func() error {
			n := &model.Node{
				ID:        uuid.New(),
				Hash:      p.hash,
				Server:    p.server,
				Port:      p.port,
				Password:  p.password,
				Protocol:  p.protocol,
				Raw:       string(p.rawJSON),
				Alive:     false,
				Score:     0,
				CreatedAt: time.Now(),
				UpdatedAt: time.Now(),
			}
			if err := tx.Create(n).Error; err != nil {
				return err
			}
			nodeID = n.ID
			return nil
		}

		var existing model.Node
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			lock = lock.Clauses(clause.Locking{Strength: "KEY SHARE"})
		}
		err := lock.Select("id", "archived_at").Where("hash = ?", p.hash).First(&existing).Error
		if err == nil {
			if existing.ArchivedAt != nil {
				return errNodeRetired
			}
			result := tx.Model(&existing).Where("archived_at IS NULL").Updates(map[string]interface{}{
				"raw":        string(p.rawJSON),
				"port":       p.port,
				"server":     p.server, // identity is stable, address is not: refresh the dial target
				"updated_at": time.Now(),
			})
			if result.Error != nil {
				return fmt.Errorf("refresh existing node: %w", result.Error)
			}
			if result.RowsAffected == 0 {
				// A zero-row update means the parent disappeared or the lock
				// was bypassed. Re-enter the new-node branch so no orphan
				// mapping can be committed (Astra-05(3) / B-L3).
				if err := createNode(); err != nil {
					return err
				}
			} else {
				nodeID = existing.ID
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("read existing node: %w", err)
		} else {
			if err := createNode(); err != nil {
				return err
			}
		}

		// Ensure source → node mapping (idempotent).
		// A failed write used to end the closure with nil, so the transaction
		// committed as if the refresh and the mapping had both happened.
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&model.NodeSource{NodeID: nodeID, SourceID: sourceID, CreatedAt: time.Now()}).Error; err != nil {
			return fmt.Errorf("ensure source mapping: %w", err)
		}
		return nil
	})
	return nodeID, err
}

// nodeHash returns a stable, content-based identifier for a proxy node.
// Algorithm mirrors paily-fetch's node.Hash:
//
//	canonical = "type|server|port_int|auth_credential"
//	digest    = hex(sha256(canonical)[:16])  — 32-char hex string
//
// The protocol type is lower-cased first: feeds that spell the same protocol
// "VLESS" and "vless" across pulls must hash to one identity (round 3 finding
// C5), and nodeAuth's switch is case-sensitive by construction.
func nodeHash(clash map[string]any) string {
	ptype, _ := clash["type"].(string)
	ptype = strings.ToLower(ptype)
	server, _ := clash["server"].(string)
	port := clashPort(clash)
	if ptype == "" || server == "" || port == 0 {
		return ""
	}
	auth := normalizeCredential(nodeAuth(ptype, clash))
	canonical := fmt.Sprintf("%s|%s|%d|%s", ptype, hashIdentityServer(server), port, auth)
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:16])
}

// hashIdentityServer collapses a rotating hostname prefix to the stable
// backend name it decorates, so re-fetching the same node does not mint a new
// identity every round.
//
// Observed scheme (ikuuu, 2026-11-18): the subscription returns
// "<7 random alnum>-g03.<stable>.entry.<domain>" and picks a NEW random prefix
// on every request, e.g.
//
//	15ofrbw-g03.jp06-jz-vm0.entry.fr0528.art
//	7phwdel-g03.jp06-jz-vm0.entry.fr0528.art
//
// Because nodeHash covers server, every fetch produced 7 brand-new hashes; the
// previous rows were deleted with their check history, so the source could never
// accumulate a measurement (0 deep checks ever, verified before this change).
// The rotating label is transport decoration, not identity — the backend is the
// stable remainder — so it is stripped for hashing only.
//
// The match is deliberately narrow (exactly one short alnum label in front of
// "g03.") so no other source changes identity: at introduction this pattern
// occurred in 7 nodes of exactly one source and nowhere else in the pool.
func hashIdentityServer(server string) string {
	const marker = "-g03."
	if i := strings.Index(server, marker); i > 0 {
		head := server[:i]
		if len(head) >= 6 && len(head) <= 8 && isLowerAlnum(head) {
			return server[i+1:] // keep "g03.<stable>", drop the rotating label
		}
	}
	return server
}

// isLowerAlnum reports whether s consists only of [a-z0-9].
func isLowerAlnum(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

// normalizeCredential repeatedly percent-decodes a credential string until
// it stabilises. This ensures that the same underlying credential encoded
// at different nesting depths (e.g. %25-escaped multiple times) always
// produces the same canonical form for hashing.
func normalizeCredential(s string) string {
	for {
		decoded, err := url.PathUnescape(s)
		if err != nil || decoded == s {
			return s
		}
		s = decoded
	}
}

// nodeAuth returns the primary authentication credential for the given protocol.
// Mirrors paily-fetch's node.authField.
func nodeAuth(ptype string, clash map[string]any) string {
	switch ptype {
	case "vmess", "vless":
		s, _ := clash["uuid"].(string)
		return s
	case "trojan", "anytls", "hysteria", "hysteria2":
		s, _ := clash["password"].(string)
		return s
	case "tuic":
		// TUIC V5 uses uuid; V4 uses only password.
		if uuid, ok := clash["uuid"].(string); ok && uuid != "" {
			s, _ := clash["password"].(string)
			return uuid + ":" + s
		}
		s, _ := clash["password"].(string)
		return s
	case "ss", "ssr":
		s, _ := clash["password"].(string)
		return s
	case "wireguard":
		s, _ := clash["private-key"].(string)
		return s
	case "socks5", "http":
		user, _ := clash["username"].(string)
		pass, _ := clash["password"].(string)
		return user + ":" + pass
	case "mieru":
		user, _ := clash["username"].(string)
		pass, _ := clash["password"].(string)
		return user + ":" + pass
	case "sudoku":
		s, _ := clash["key"].(string)
		return s
	case "snell":
		s, _ := clash["psk"].(string)
		return s
	default:
		return ""
	}
}

// clashPort extracts the port field as int (handles float64/int/int64).
// Mirrors paily-fetch's node.clashPort.
//
// A port outside 1..65535, or a fractional JSON number, is not a valid dial
// target: return 0 so nodeHash rejects the node as incomplete identity (P1-E).
func clashPort(clash map[string]any) int {
	var p int
	switch v := clash["port"].(type) {
	case int:
		p = v
	case float64:
		p = int(v)
		if float64(p) != v {
			return 0
		}
	case int64:
		p = int(v)
	default:
		return 0
	}
	if p < 1 || p > 65535 {
		return 0
	}
	return p
}

// strField extracts a string value from a map[string]interface{}.
func strField(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// parsedNode is one node decoded from a fetch payload, ready for upsert.
type parsedNode struct {
	hash     string
	protocol string
	server   string
	port     int
	password string
	rawJSON  []byte
}

// zeroYieldProtocols are protocols whose free-list entries have never passed
// a single check in this deployment (observed n>=600, all i/o timeout at the
// TCP layer). They are not rejected outright — a genuine revival would then
// be invisible forever — but they are held to a small pool quota so one dead
// protocol family cannot crowd out the probe budget.
var zeroYieldProtocols = map[string]bool{
	"ss": true, "ssr": true, "hysteria2": true, "socks5": true,
	"tuic": true, "anytls": true, "wireguard": true,
}

func endpointKey(server string, port int) string {
	return server + ":" + strconv.Itoa(port)
}

// gateIncoming applies the ingress cap described at the call site.
// Ordering is preserved: nodes that already exist pass first, then new
// entries are admitted until their endpoint or protocol quota is spent.
// On top of that, sources at priority 0 (public/free lists) may introduce
// at most ingress_max_new_per_source brand-new nodes per round: a firehose
// source posting 400+ entries per round otherwise claims the whole probe
// budget for a ~10% yield, and the checker pool becomes its backlog
// (2026-11-15: kooker-jp 469 nodes/round, 40 alive). Higher-priority
// sources — paid airports (1) and self-built (2) — are exempt.
func (u *UpsertService) gateIncoming(ctx context.Context, sourceID uuid.UUID, sourcePriority int, incoming []parsedNode) ([]parsedNode, error) {
	limits, err := settings.Limits(ctx, u.db, map[string]int{
		"ingress_max_per_endpoint": 3, "ingress_zero_yield_quota": 20, "ingress_max_new_per_source": 40,
		"ingress_backlog_soft": 50, "ingress_backlog_hard": 200, "ingress_backlog_soft_cap": 30, "ingress_backlog_hard_cap": 10,
	})
	if err != nil {
		return nil, err
	}
	maxPerEndpoint := limits["ingress_max_per_endpoint"]
	zeroQuota := limits["ingress_zero_yield_quota"]
	if maxPerEndpoint == 0 {
		maxPerEndpoint = 3
	}
	maxNewPerSource := limits["ingress_max_new_per_source"]
	if sourcePriority > 0 {
		maxNewPerSource = 0
	}

	// Backlog throttle (2026-11-22). The per-source cap above is flat, so a
	// firehose source and a high-yield source are throttled identically — and a
	// flat cap does not react to how far behind the checker already is. Measured
	// that evening: four free-list sources had 370/273/248/150 unprobed nodes
	// while ssrsub-ssr had 41 unprobed and a 55% yield. A flat cap treats the
	// high-yield source as harshly as the firehose.
	//
	// This throttle keys on what the source actually owes the checker: nodes
	// admitted but never probed. A source that keeps up pays nothing, so it
	// cannot be punished for growing, and a brand-new source starts at zero
	// backlog and is therefore never throttled by accident.
	backlogSoft := limits["ingress_backlog_soft"]
	backlogHard := limits["ingress_backlog_hard"]
	capSoft := limits["ingress_backlog_soft_cap"]
	capHard := limits["ingress_backlog_hard_cap"]
	backlog := 0
	if backlogSoft > 0 || backlogHard > 0 {
		var pending int
		if err := u.db.WithContext(ctx).Raw(
			"SELECT count(*) FROM node_sources ns JOIN nodes n ON n.id = ns.node_id"+
				" WHERE ns.source_id = ? AND n.archived_at IS NULL"+
				" AND NOT EXISTS (SELECT 1 FROM node_initial_checks c WHERE c.node_id = n.id)",
			sourceID).Scan(&pending).Error; err != nil {
			return nil, fmt.Errorf("read source backlog: %w", err)
		}
		backlog = pending
	}
	dynamicCap := 0
	switch {
	case backlogHard > 0 && capHard > 0 && backlog >= backlogHard:
		dynamicCap = capHard
	case backlogSoft > 0 && capSoft > 0 && backlog >= backlogSoft:
		dynamicCap = capSoft
	}
	if dynamicCap > 0 && (maxNewPerSource == 0 || dynamicCap < maxNewPerSource) {
		maxNewPerSource = dynamicCap
	}

	// Which of these hashes are already in the pool? Those are refreshes,
	// not additions, and must never be dropped by a quota.
	hashes := make([]string, 0, len(incoming))
	for _, p := range incoming {
		hashes = append(hashes, p.hash)
	}
	existing := make(map[string]struct{})
	retired := make(map[string]struct{})
	var rows []struct {
		Hash       string
		IsArchived bool
	}
	// Chunked: an unbounded IN list can exceed PostgreSQL's 65535-parameter
	// cap on a firehose snapshot (audit 1-7).
	for start := 0; start < len(hashes); start += 500 {
		end := start + 500
		if end > len(hashes) {
			end = len(hashes)
		}
		var chunkRows []struct {
			Hash       string
			IsArchived bool
		}
		if err := u.db.WithContext(ctx).Model(&model.Node{}).
			Select("hash, archived_at IS NOT NULL AS is_archived").
			Where("hash IN ?", hashes[start:end]).Scan(&chunkRows).Error; err != nil {
			return nil, fmt.Errorf("read existing node hashes: %w", err)
		}
		rows = append(rows, chunkRows...)
	}
	{
		for _, r := range rows {
			if r.IsArchived {
				retired[r.Hash] = struct{}{}
			} else {
				existing[r.Hash] = struct{}{}
			}
		}
	}

	// Current pool pressure, keyed the way the rules reason about it. Nodes
	// mapped to THIS source are excluded: their slots free up the moment the
	// replacement snapshot passes the gate, and counting them made a
	// self-replacing source trip its own endpoint cap (round 3 finding N3).
	var epRows []struct {
		Server string
		Port   int
		N      int
	}
	// Retired nodes are not current pressure: counting them let dead entries
	// hold endpoint slots against live nodes for good.
	if err := u.db.WithContext(ctx).Model(&model.Node{}).
		Where("archived_at IS NULL AND id NOT IN (SELECT node_id FROM node_sources WHERE source_id = ?)", sourceID).
		Select("server, port, count(*) as n").Group("server, port").Scan(&epRows).Error; err != nil {
		return nil, fmt.Errorf("read endpoint counts: %w", err)
	}
	epCount := make(map[string]int, len(epRows))
	for _, r := range epRows {
		epCount[endpointKey(r.Server, r.Port)] = r.N
	}
	var protoRows []struct {
		Protocol string
		N        int
	}
	if err := u.db.WithContext(ctx).Model(&model.Node{}).
		Where("archived_at IS NULL").
		Select("protocol, count(*) as n").Group("protocol").Scan(&protoRows).Error; err != nil {
		return nil, fmt.Errorf("read protocol counts: %w", err)
	}
	protoCount := make(map[string]int, len(protoRows))
	for _, r := range protoRows {
		protoCount[r.Protocol] = r.N
	}

	out := make([]parsedNode, 0, len(incoming))
	seen := make(map[string]struct{}, len(incoming))
	droppedEP, droppedProto, droppedDup, droppedRetired, droppedNewSrc := 0, 0, 0, 0, 0
	newAdmitted := 0
	for _, p := range incoming {
		if _, dup := seen[p.hash]; dup {
			droppedDup++
			continue
		}
		seen[p.hash] = struct{}{}
		if _, ok := retired[p.hash]; ok {
			droppedRetired++
			continue
		}
		if _, ok := existing[p.hash]; ok {
			out = append(out, p)
			continue
		}
		// Per-source throttle on brand-new nodes (priority-0 sources only).
		if maxNewPerSource > 0 && newAdmitted >= maxNewPerSource {
			droppedNewSrc++
			continue
		}
		if zeroYieldProtocols[p.protocol] && protoCount[p.protocol] >= zeroQuota {
			droppedProto++
			continue
		}
		k := endpointKey(p.server, p.port)
		if epCount[k] >= maxPerEndpoint {
			droppedEP++
			continue
		}
		epCount[k]++
		protoCount[p.protocol]++
		newAdmitted++
		out = append(out, p)
	}
	if droppedEP+droppedProto+droppedDup+droppedRetired+droppedNewSrc > 0 {
		log.Info().
			Int("in", len(incoming)).Int("kept", len(out)).
			Int("endpoint_cap", droppedEP).Int("protocol_quota", droppedProto).Int("dup", droppedDup).Int("retired", droppedRetired).
			Int("source_new_cap", droppedNewSrc).
			Int("backlog", backlog).
			Int("new_cap_applied", maxNewPerSource).
			Msg("node upsert: ingress gate filtered")
	}
	return out, nil
}

// lookupHost is the resolver seam for the hostname guard, mirroring
// extaccess's lookupProbeHost: production uses the system resolver, tests
// stub it so no test depends on real DNS answers.
var lookupHost = net.DefaultResolver.LookupHost

// reservedHosts resolves every hostname in the batch and classifies it:
// "reserved" for names that resolve into reserved space (dangerous — prune
// their old mappings), "failed" for names the resolver could not answer
// (transient — keep their old mappings and let the source re-feed, round 3
// finding N2). A host absent from the map passed the guard. Workers are
// bounded and each lookup carries its own short timeout.
func reservedHosts(ctx context.Context, hosts []string) map[string]string {
	out := make(map[string]string, len(hosts))
	if len(hosts) == 0 {
		return out
	}
	type verdict struct {
		host  string
		class string
	}
	// Fixed worker pool: one goroutine per host behind a semaphore was still
	// O(hosts) goroutines when a feed carries thousands of hostnames (P1-E).
	const workerCount = 32
	jobs := make(chan string)
	results := make(chan verdict, len(hosts))
	var wg sync.WaitGroup
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for host := range jobs {
				rctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
				addrs, err := lookupHost(rctx, host)
				cancel()
				if err != nil || len(addrs) == 0 {
					// Fail closed: an unresolvable name is skipped rather than
					// probed blind, but its class tells the prune pass to keep the
					// existing mapping for a retry.
					results <- verdict{host: host, class: "failed"}
					continue
				}
				for _, a := range addrs {
					if IsUnroutableServer(a) {
						results <- verdict{host: host, class: "reserved"}
						break
					}
				}
			}
		}()
	}
	for _, h := range hosts {
		jobs <- h
	}
	close(jobs)
	wg.Wait()
	close(results)
	for v := range results {
		out[v.host] = v.class
	}
	return out
}

// ReservedHostClasses resolves hostnames and returns the same classifications
// used during ingest ("reserved", "failed"; absent = passed). The checker
// dispatch path re-runs it at dispatch time so a name that answered public at
// ingest but rebinds into reserved space before the external checker dials
// it is withheld from that round (B1-2).
func ReservedHostClasses(ctx context.Context, hosts []string) map[string]string {
	return reservedHosts(ctx, hosts)
}

// IsUnroutableServer reports whether a node's server address is structurally
// undialable: loopback, unspecified, private, link-local, CGNAT or multicast
// space. Only literal IPs are judged; hostnames are left alone because a
// name may legitimately point anywhere. Hostnames are gated by
// reservedHosts at ingest time and revalidated at dispatch time in the
// checker and distribution paths.
func IsUnroutableServer(srv string) bool {
	s := strings.TrimSpace(srv)
	if s == "" {
		return false
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return false // hostname or something the parser will reject elsewhere
	}
	return ip.IsLoopback() ||
		ip.IsUnspecified() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() ||
		isCGNAT(ip) ||
		isReservedV4(ip) ||
		isSiteLocalV6(ip)
}

// isReservedV4 reports IPv4 ranges the dialer must never reach beyond the
// stdlib checks: the 240.0.0.0/4 reserved block (including 255.255.255.255
// broadcast) and 198.18.0.0/15, the benchmark range some intranets route.
func isReservedV4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4[0] >= 240 {
		return true
	}
	return v4[0] == 198 && (v4[1] == 18 || v4[1] == 19)
}

// isSiteLocalV6 reports fec0::/10, the IPv6 site-local range that was
// deprecated but still routes inside some intranets.
func isSiteLocalV6(ip net.IP) bool {
	if ip.To4() != nil {
		return false
	}
	v6 := ip.To16()
	if v6 == nil {
		return false
	}
	return v6[0] == 0xfe && v6[1]&0xc0 == 0xc0
}

// isCGNAT reports whether ip falls in 100.64.0.0/10, the carrier-grade NAT range
// that no public peer can reach.
func isCGNAT(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
}
