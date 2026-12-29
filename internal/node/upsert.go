package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/Eiyuuzaki/paily-on-nas/internal/sourcelock"
	pailyfetchnode "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// errNodeRetired marks an archived tombstone hash (F1-16): the node was
// deliberately retired and must not be refreshed or re-mapped.
var errNodeRetired = errors.New("node upsert: node hash is retired (archived tombstone)")

// errSourceNotActive aborts mapping writes when the source row is locked and
// re-read as non-active inside the write transaction. Another instance's
// MarkDeadAndClean may commit after UpsertFromFetchResult's initial status
// read; the process-local sourcelock cannot fence a different process.
var errSourceNotActive = errors.New("node upsert: source is no longer active")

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
func (u *UpsertService) ensureMappingAfterConflict(ctx context.Context, sourceID uuid.UUID, hash string, contentHash string) (uuid.UUID, error) {
	var nodeID uuid.UUID
	err := u.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockActiveSource(tx, sourceID, contentHash); err != nil {
			return err
		}
		var existing model.Node
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			// FOR SHARE, not KEY SHARE: KEY SHARE does not conflict with an
			// UPDATE that only sets archived_at, so an archiver could commit
			// between this read and the mapping insert, attaching the source
			// to a tombstone. SHARE blocks that update until this
			// transaction commits (audit R11/A11).
			lock = lock.Clauses(clause.Locking{Strength: "SHARE"})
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
	inboxID uuid.UUID,
	success bool,
	nodes []json.RawMessage,
) error {
	return u.UpsertFromFetchResultVersioned(ctx, sourceID, inboxID, success, nodes, "")
}

// UpsertFromFetchResultVersioned is UpsertFromFetchResult fenced by the
// content version the result was captured under. A result from a
// superseded subscription returns model.ErrStaleContentVersion and
// writes nothing: the version is re-checked under the source row lock at
// every mapping write and prune, so a switch mid-ingest cannot let the
// old snapshot delete the new subscription's mappings or orphaned nodes
// (F01). An empty contentHash is a legacy row, treated as current.
func (u *UpsertService) UpsertFromFetchResultVersioned(
	ctx context.Context,
	sourceID uuid.UUID,
	inboxID uuid.UUID,
	success bool,
	nodes []json.RawMessage,
	contentHash string,
) error {
	unlock := sourcelock.Lock(sourceID)
	defer unlock()

	// Guard: if this source is already dead, reject the submission so that
	// in-flight fetcher results cannot re-create node mappings for a condemned
	// source.  Those mappings would become permanent zombies because
	// CheckNodeDead returns false early for dead sources.
	var src model.Source
	if err := u.db.WithContext(ctx).Select("status", "priority", "content_hash").First(&src, "id = ?", sourceID).Error; err != nil {
		return fmt.Errorf("node upsert: read source: %w", err)
	}
	if contentHash != "" && contentHash != src.ContentHash {
		return model.ErrStaleContentVersion
	}
	if !success {
		return nil
	}
	if src.Status != "active" {
		return nil
	}

	if len(nodes) == 0 {
		return removeSourceMappingsVersioned(ctx, u.db, sourceID, contentHash)
	}

	// Parse every node exactly once and fold identity aliases here so the
	// hostname pre-scan and ingest loop read the same folded map. Otherwise a
	// feed carrying only "Server" would be invisible to the case-sensitive
	// pre-scan but folded into "server" by ingest, bypassing the reserved-host
	// guard (audit R14/C-01).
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
		stripIdentityAliases(fields)
		stripDialerProxy(fields)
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
			// Collect in the same normalized form the ingest loop stores
			// and looks up below: keying verdicts by the feed's raw
			// spelling let "EVIL.example" / "evil.example." resolve as
			// reserved yet miss the normalized lookup, admitting the
			// node past the fail-closed guard (R12/C-01).
			s := pailyfetchnode.NormalizeIdentityServer(strField(p.fields, "server"))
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
	skippedReserved, skippedFailed, skippedIncomplete, skippedProtocol := 0, 0, 0, 0
	// Endpoints whose snapshot entry was skipped for an unsupported
	// protocol or incomplete identity (audit R22/C-1): the feed still
	// publishes the endpoint, so its existing mapping must not be pruned
	// as feed-absent (sole-source pruning deletes the node and its whole
	// check history). Merged into protectedEndpoints at the prune pass,
	// where an admitted replacement at the same endpoint supersedes it.
	// Entries without a parseable server:port cannot be located and keep
	// the existing prune behaviour.
	skippedProtectedEndpoints := make(map[string]struct{})
	for _, p := range parsed {
		fields := p.fields
		proto := normalizeIngestProtocol(strField(fields, "type"))
		if proto == "" {
			if srv := pailyfetchnode.NormalizeIdentityServer(strField(fields, "server")); srv != "" {
				if port := clashPort(fields); port != 0 {
					skippedProtectedEndpoints[endpointKey(srv, port)] = struct{}{}
				}
			}
			skippedProtocol++
			continue
		}
		fields["type"] = proto
		// The guard resolved the trimmed name, so the ingest must store
		// and hash the same trimmed value: a whitespace-wrapped variant
		// would read as a different node and slip the reserved-space gate
		// (round 3 finding N1).
		srv := pailyfetchnode.NormalizeIdentityServer(strField(fields, "server"))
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
			if srv != "" {
				if port := clashPort(fields); port != 0 {
					skippedProtectedEndpoints[endpointKey(srv, port)] = struct{}{}
				}
			}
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
		if skippedReserved > 0 && skippedFailed == 0 && skippedIncomplete == 0 && skippedProtocol == 0 {
			// Every entry was refused because its address is reserved space —
			// the feed now publishes junk only. Treat it like an empty snapshot
			// and prune this source's old mappings instead of erroring, which
			// left them in place forever (round 4 P0-2 F2).
			log.Warn().
				Int("skipped_reserved", skippedReserved).
				Int("skipped_incomplete", skippedIncomplete).
				Int("skipped_protocol", skippedProtocol).
				Msg("node upsert: every entry refused as reserved; pruning old mappings")
			return removeSourceMappingsVersioned(ctx, u.db, sourceID, contentHash)
		}
		return errors.New("node upsert: no usable entries in non-empty snapshot")
	}
	incoming, rejected, err := u.gateIncoming(ctx, sourceID, src.Priority, inboxID, incoming, skippedProtectedEndpoints, reserved)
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
		Port   int       `gorm:"column:port"`
	}
	if err := u.db.WithContext(ctx).Raw(`
		SELECT ns.node_id, n.server AS host, n.port AS port
		FROM node_sources ns JOIN nodes n ON n.id = ns.node_id
		WHERE ns.source_id = ?`, sourceID).Scan(&oldMappings).Error; err != nil {
		return fmt.Errorf("node upsert: load old mappings: %w", err)
	}

	if len(incoming) == 0 && len(rejected) > 0 {
		// The gate rejected every surviving entry (endpoint pressure, per-path
		// quota). Keep non-retired old mappings so a credential rotation at a
		// saturated endpoint cannot zero the source — but retired tombstones
		// never protect mappings, even when mixed with quota-rejected entries
		// (PR #35 mixed-snapshot gap). Only archived mappings are removed.
		log.Warn().Int("snapshot", len(parsed)).Int("kept_mappings", len(oldMappings)).
			Msg("node upsert: gate rejected every non-retired entry; keeping non-retired mappings")
		return u.pruneArchivedMappings(ctx, sourceID, contentHash)
	}

	// Upsert each incoming node.
	// Each node is handled inside a transaction so the SELECT-then-INSERT is
	// atomic: concurrent callers that share a node cannot both take the "insert
	// new node" branch, preventing a lost NodeSource mapping when the second
	// INSERT fails with a UNIQUE constraint violation.
	newNodeIDs := make(map[uuid.UUID]struct{}, len(incoming))
	admittedEndpoints := make(map[string]struct{}, len(incoming))
	for _, p := range incoming {
		nodeID, err := u.upsertOne(ctx, sourceID, p, contentHash)
		if err != nil {
			if errors.Is(err, errSourceNotActive) {
				// Another instance marked the source dead. Stop this snapshot
				// without error; its cleanup already deleted (or, holding the
				// row lock, will delete) every mapping we committed earlier.
				log.Info().Str("source_id", sourceID.String()).
					Msg("node upsert: source became non-active mid-ingest; stopping writes")
				return nil
			}
			if errors.Is(err, model.ErrStaleContentVersion) {
				// Source switched subscription mid-ingest (F01): stop
				// before any further write or prune.
				return model.ErrStaleContentVersion
			}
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
			id, cerr := u.ensureMappingAfterConflict(ctx, sourceID, p.hash, contentHash)
			if errors.Is(cerr, errSourceNotActive) {
				log.Info().Str("source_id", sourceID.String()).
					Msg("node upsert: source became non-active during conflict adoption; stopping writes")
				return nil
			}
			if errors.Is(cerr, model.ErrStaleContentVersion) {
				return model.ErrStaleContentVersion
			}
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
			admittedEndpoints[endpointKey(p.server, p.port)] = struct{}{}
			continue
		}
		newNodeIDs[nodeID] = struct{}{}
		admittedEndpoints[endpointKey(p.server, p.port)] = struct{}{}
	}

	// Prune only after every upsert succeeded. A failed prune must also be
	// retryable: never leave a detached node with partially deleted history.
	//
	// A stale candidate whose dial host failed DNS this round is NOT pruned:
	// the guard skipped it for a transient reason, and deleting its mapping
	// (and, once orphaned, its whole check history) would cost the node its
	// accumulated measurements for a resolver hiccup. Reserved-resolving and
	// feed-absent nodes prune as before.
	// Endpoints whose replacement the gate rejected protect this source's
	// existing mapping at that endpoint: a credential rotation at a
	// saturated endpoint produces a new hash the gate caps out, and pruning
	// the old mapping then orphaned its check history even though the feed
	// still publishes the endpoint (audit R11/A4). The all-rejected case
	// already returns early above; this covers partial rejection.
	protectedEndpoints := make(map[string]struct{}, len(rejected)+len(skippedProtectedEndpoints))
	for endpoint := range skippedProtectedEndpoints {
		if _, admitted := admittedEndpoints[endpoint]; !admitted {
			protectedEndpoints[endpoint] = struct{}{}
		}
	}
	for _, r := range rejected {
		// An admitted replacement at the same endpoint supersedes the
		// old mapping; protection only applies when nothing was
		// admitted there (cross-review R11).
		if _, admitted := admittedEndpoints[endpointKey(r.server, r.port)]; !admitted {
			protectedEndpoints[endpointKey(r.server, r.port)] = struct{}{}
		}
	}
	stale := make([]model.NodeSource, 0, len(oldMappings))
	for _, m := range oldMappings {
		if _, ok := newNodeIDs[m.NodeID]; !ok {
			if reserved[pailyfetchnode.NormalizeIdentityServer(m.Host)] == "failed" {
				log.Info().Str("host", m.Host).Msg("node upsert: keeping mapping of DNS-failed node for retry")
				continue
			}
			if _, protected := protectedEndpoints[endpointKey(m.Host, m.Port)]; protected {
				log.Info().Str("host", m.Host).Int("port", m.Port).
					Msg("node upsert: keeping mapping whose replacement was gate-rejected")
				continue
			}
			stale = append(stale, model.NodeSource{NodeID: m.NodeID, SourceID: sourceID})
		}
	}
	if len(stale) == 0 {
		return nil
	}
	return u.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockActiveSource(tx, sourceID, contentHash); err != nil {
			if errors.Is(err, errSourceNotActive) {
				return nil
			}
			return err
		}
		return pruneMappings(tx, stale)
	})
}

// pruneArchivedMappings removes only this source's mappings that point to
// archived tombstones, leaving non-retired mappings untouched.
func (u *UpsertService) pruneArchivedMappings(ctx context.Context, sourceID uuid.UUID, contentHash string) error {
	return u.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockActiveSource(tx, sourceID, contentHash); err != nil {
			if errors.Is(err, errSourceNotActive) {
				return nil
			}
			return err
		}
		var mappings []model.NodeSource
		if err := tx.Model(&model.NodeSource{}).
			Select("node_sources.node_id, node_sources.source_id").
			Joins("JOIN nodes ON nodes.id = node_sources.node_id").
			Where("node_sources.source_id = ? AND nodes.archived_at IS NOT NULL", sourceID).
			Find(&mappings).Error; err != nil {
			return err
		}
		return pruneMappings(tx, mappings)
	})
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

// removeSourceMappingsVersioned clears a source's mappings for an empty
// snapshot, fenced by content version under the source row lock (F01).
// Cleanup paths that must run regardless of version or status keep using
// removeSourceMappings.
func removeSourceMappingsVersioned(ctx context.Context, db *gorm.DB, sourceID uuid.UUID, contentHash string) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockActiveSource(tx, sourceID, contentHash); err != nil {
			if errors.Is(err, errSourceNotActive) {
				return nil
			}
			return err
		}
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

	// Match node deletion's parent-before-child lock order (R9-03).
	if tx.Dialector.Name() == "postgres" {
		for _, m := range ordered {
			var parent model.Node
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Select("id").Where("id = ?", m.NodeID).First(&parent).Error; err != nil &&
				!errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("lock node before pruning: %w", err)
			}
		}
	}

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
		for _, table := range []any{&model.NodeInitialCheck{}, &model.NodeDeepCheck{}, &model.NodeTagScore{}, &model.NodeTimeHealth{}} {
			if err := tx.Delete(table, "node_id = ?", m.NodeID).Error; err != nil {
				return fmt.Errorf("delete orphan history: %w", err)
			}
		}
		// Same live-lease retention as node Delete (reaudit5 L3): the
		// urgent row is the lease tombstone until ack or expiry.
		if err := tx.Delete(&model.UrgentCheck{},
			"node_id = ? AND (run_id IS NULL OR lease_until IS NULL OR lease_until <= ?)",
			m.NodeID, time.Now().UTC()).Error; err != nil {
			return fmt.Errorf("delete orphan history: %w", err)
		}
	}
	return nil
}

// lockActiveSource takes the source row lock at the start of a mapping-write
// transaction and re-checks status. MarkDeadAndClean's conditional UPDATE on
// the same row serializes against this lock:
//   - if cleanup commits first, we observe status != active and write nothing;
//   - if we lock first, our mapping commits before cleanup's status flip and
//     cleanup's mapping deletion removes what we just wrote.
//
// Thus an upsert from another instance cannot leave mappings on a dead source.
func lockActiveSource(tx *gorm.DB, sourceID uuid.UUID, contentHash string) error {
	q := tx.Select("status", "content_hash")
	if tx.Dialector.Name() == "postgres" {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var src model.Source
	if err := q.First(&src, "id = ?", sourceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errSourceNotActive
		}
		return fmt.Errorf("lock source row: %w", err)
	}
	if contentHash != "" && contentHash != src.ContentHash {
		return model.ErrStaleContentVersion
	}
	if src.Status != "active" {
		return errSourceNotActive
	}
	return nil
}

// upsertOne performs one node refresh and mapping write in one transaction.
// The parent row is locked before updating it so node deletion cannot
// interleave between the refresh and mapping insert (Astra-05).
func (u *UpsertService) upsertOne(ctx context.Context, sourceID uuid.UUID, p parsedNode, contentHash string) (uuid.UUID, error) {
	var nodeID uuid.UUID
	err := u.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockActiveSource(tx, sourceID, contentHash); err != nil {
			return err
		}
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
			// Use FOR UPDATE rather than FOR SHARE: upgrading a SHARE lock
			// for the refresh UPDATE can deadlock with another process
			// (40P01). UPDATE still blocks the archiver (audit R15/C-09).
			lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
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

// nodeHash retains its historical call site while delegating identity
// calculation to the paily-fetch implementation used by ingestion migrations.
func nodeHash(clash map[string]any) string {
	return pailyfetchnode.Hash(clash)
}

// normalizeCredential repeatedly percent-decodes a credential string until
// it stabilises. This ensures that the same underlying credential encoded
// at different nesting depths (e.g. %25-escaped multiple times) always
// produces the same canonical form for hashing.
func normalizeCredential(s string) string {
	return pailyfetchnode.NormalizeCredential(s)
}

// nodeAuth returns the primary authentication credential for the given protocol.
// Mirrors paily-fetch's node.authField.
func nodeAuth(ptype string, clash map[string]any) string {
	return pailyfetchnode.AuthField(ptype, clash)
}

// clashPort extracts the port field as int (handles float64/int/int64).
// Mirrors paily-fetch's node.clashPort.
//
// A port outside 1..65535, or a fractional JSON number, is not a valid dial
// target: return 0 so nodeHash rejects the node as incomplete identity (P1-E).
func clashPort(clash map[string]any) int {
	return pailyfetchnode.ClashPort(clash)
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

func normalizeIngestProtocol(raw string) string {
	p := pailyfetchnode.NormalizeProtocol(raw)
	if !pailyfetchnode.SupportedProtocol(p) {
		return ""
	}
	return p
}

func stripIdentityAliases(fields map[string]interface{}) {
	pailyfetchnode.NormalizeIdentityKeys(fields)
}

// stripDialerProxy drops a source-supplied "dialer-proxy" (any key spelling)
// at ingest. The value names a proxy in the *source's* config; Paily renames
// every node at distribution, so the reference dangles in the clash output
// and mihomo rejects the whole subscription, while sing-box/links ignore
// the field and dial direct. Stripping here makes all three formats agree
// on direct dialling — the same path the checker probed. Paily's own chain
// relays re-add the field at distribution time (see distribution/chain.go);
// distribution and the clash generator also strip stored legacy rows.
func stripDialerProxy(fields map[string]interface{}) {
	for k := range fields {
		if strings.EqualFold(k, "dialer-proxy") || strings.EqualFold(k, "dialer_proxy") {
			delete(fields, k)
		}
	}
}

func endpointKey(server string, port int) string {
	return pailyfetchnode.NormalizeIdentityServer(server) + ":" + strconv.Itoa(port)
}

// gateIncoming applies the ingress cap described at the call site.
// Existing nodes retain their occupancy, while new entries are admitted until
// their endpoint or protocol quota is spent.
// On top of that, sources at priority 0 (public/free lists) may introduce
// at most ingress_max_new_per_source brand-new nodes per round: a firehose
// source posting 400+ entries per round otherwise claims the whole probe
// budget for a ~10% yield, and the checker pool becomes its backlog
// (2026-11-15: kooker-jp 469 nodes/round, 40 alive). Higher-priority
// sources — paid airports (1) and self-built (2) — are exempt.
//
// The second return value is the gate-rejected entries (quota/cap drops, not
// duplicates or retired tombstones): their endpoints protect this source's
// existing mappings from the prune pass (audit R11/A4).
func (u *UpsertService) gateIncoming(ctx context.Context, sourceID uuid.UUID, sourcePriority int, inboxID uuid.UUID, incoming []parsedNode, skippedProtected map[string]struct{}, reserved map[string]string) ([]parsedNode, []parsedNode, error) {
	// A8: a durable inbox row decides admission once. Retries reuse the
	// persisted set, so nodes admitted (and written) by an earlier
	// attempt cannot free quota for a second new endpoint.
	if inboxID != uuid.Nil {
		admitted, decided, err := u.loadAdmission(ctx, inboxID)
		if err != nil {
			return nil, nil, err
		}
		if decided {
			out := make([]parsedNode, 0, len(incoming))
			var rejected []parsedNode
			seen := make(map[string]struct{}, len(incoming))
			for _, p := range incoming {
				if _, dup := seen[p.hash]; dup {
					continue
				}
				seen[p.hash] = struct{}{}
				if _, ok := admitted[p.hash]; ok {
					out = append(out, p)
				} else {
					// Absent from the stored admission = rejected by the
					// original gate; its endpoint protects the old mapping
					// from prune on every retry (audit R11/A4).
					rejected = append(rejected, p)
				}
			}
			rejected, err = u.dropRetired(ctx, rejected)
			if err != nil {
				return nil, nil, err
			}
			return out, rejected, nil
		}
		out, rejected, err := u.gateIncomingFresh(ctx, sourceID, sourcePriority, incoming, skippedProtected, reserved)
		if err != nil {
			return nil, nil, err
		}
		if err := u.storeAdmission(ctx, inboxID, out); err != nil {
			return nil, nil, err
		}
		return out, rejected, nil
	}
	return u.gateIncomingFresh(ctx, sourceID, sourcePriority, incoming, skippedProtected, reserved)
}

type inboxAdmission struct {
	Version  int      `json:"version,omitempty"`
	Admitted []string `json:"admitted"`
}

// Bump this whenever node identity hashing changes incompatibly; legacy rows
// have version 0 (audit R15/C-08).
const admissionHashVersion = 1

func (u *UpsertService) loadAdmission(ctx context.Context, inboxID uuid.UUID) (map[string]struct{}, bool, error) {
	var row struct{ AdmissionJSON *string }
	if err := u.db.WithContext(ctx).Model(&model.FetchInbox{}).
		Select("admission_json").Where("id = ?", inboxID).Take(&row).Error; err != nil {
		return nil, false, fmt.Errorf("read inbox admission: %w", err)
	}
	if row.AdmissionJSON == nil {
		return nil, false, nil
	}
	var adm inboxAdmission
	if err := json.Unmarshal([]byte(*row.AdmissionJSON), &adm); err != nil {
		return nil, false, fmt.Errorf("decode inbox admission: %w", err)
	}
	if adm.Version != admissionHashVersion {
		return nil, false, nil
	}
	set := make(map[string]struct{}, len(adm.Admitted))
	for _, h := range adm.Admitted {
		set[h] = struct{}{}
	}
	return set, true, nil
}

func (u *UpsertService) storeAdmission(ctx context.Context, inboxID uuid.UUID, admitted []parsedNode) error {
	hashes := make([]string, 0, len(admitted))
	for _, p := range admitted {
		hashes = append(hashes, p.hash)
	}
	raw, err := json.Marshal(inboxAdmission{Version: admissionHashVersion, Admitted: hashes})
	if err != nil {
		return fmt.Errorf("encode inbox admission: %w", err)
	}
	text := string(raw)
	if err := u.db.WithContext(ctx).Model(&model.FetchInbox{}).
		Where("id = ?", inboxID).
		Update("admission_json", text).Error; err != nil {
		return fmt.Errorf("store inbox admission: %w", err)
	}
	return nil
}

// dropRetired removes archived-tombstone hashes from a rejected set: a
// retired entry is not a replacement attempt and must not protect an old
// mapping from prune (audit R11/A4).
func (u *UpsertService) dropRetired(ctx context.Context, rejected []parsedNode) ([]parsedNode, error) {
	if len(rejected) == 0 {
		return rejected, nil
	}
	retired := make(map[string]struct{})
	for start := 0; start < len(rejected); start += 500 {
		end := start + 500
		if end > len(rejected) {
			end = len(rejected)
		}
		hashes := make([]string, 0, end-start)
		for _, r := range rejected[start:end] {
			hashes = append(hashes, r.hash)
		}
		var rows []struct{ Hash string }
		if err := u.db.WithContext(ctx).Model(&model.Node{}).
			Select("hash").
			Where("hash IN ? AND archived_at IS NOT NULL", hashes).
			Scan(&rows).Error; err != nil {
			return nil, fmt.Errorf("read retired hashes: %w", err)
		}
		for _, r := range rows {
			retired[r.Hash] = struct{}{}
		}
	}
	if len(retired) == 0 {
		return rejected, nil
	}
	kept := rejected[:0]
	for _, r := range rejected {
		if _, ok := retired[r.hash]; !ok {
			kept = append(kept, r)
		}
	}
	return kept, nil
}

func (u *UpsertService) gateIncomingFresh(ctx context.Context, sourceID uuid.UUID, sourcePriority int, incoming []parsedNode, skippedProtected map[string]struct{}, reserved map[string]string) ([]parsedNode, []parsedNode, error) {
	limits, err := settings.Limits(ctx, u.db, map[string]int{
		"ingress_max_per_endpoint": 3, "ingress_zero_yield_quota": 20, "ingress_max_new_per_source": 40,
		"ingress_backlog_soft": 50, "ingress_backlog_hard": 200, "ingress_backlog_soft_cap": 30, "ingress_backlog_hard_cap": 10,
	})
	if err != nil {
		return nil, nil, err
	}
	maxPerEndpoint := limits["ingress_max_per_endpoint"]
	zeroQuota := limits["ingress_zero_yield_quota"]
	if maxPerEndpoint == 0 {
		maxPerEndpoint = 3
	}
	maxNewPerSource := limits["ingress_max_new_per_source"]
	exempt := sourcePriority > 0
	if exempt {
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
			return nil, nil, fmt.Errorf("read source backlog: %w", err)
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
	if !exempt && dynamicCap > 0 && (maxNewPerSource == 0 || dynamicCap < maxNewPerSource) {
		maxNewPerSource = dynamicCap
	}

	// Which of these hashes are already in the pool? Those are refreshes,
	// not additions, and must never be dropped by a quota.
	hashes := make([]string, 0, len(incoming))
	for _, p := range incoming {
		hashes = append(hashes, p.hash)
	}
	existing := make(map[string]struct{})
	soleSource := make(map[string]struct{})
	retired := make(map[string]struct{})
	var rows []struct {
		Hash         string
		IsArchived   bool
		IsSoleSource bool
	}
	// Chunked: an unbounded IN list can exceed PostgreSQL's 65535-parameter
	// cap on a firehose snapshot (audit 1-7).
	for start := 0; start < len(hashes); start += 500 {
		end := start + 500
		if end > len(hashes) {
			end = len(hashes)
		}
		var chunkRows []struct {
			Hash         string
			IsArchived   bool
			IsSoleSource bool
		}
		if err := u.db.WithContext(ctx).Model(&model.Node{}).
			Select("hash, archived_at IS NOT NULL AS is_archived, EXISTS (SELECT 1 FROM node_sources own_ns WHERE own_ns.node_id = nodes.id AND own_ns.source_id = ?) AND NOT EXISTS (SELECT 1 FROM node_sources other_ns WHERE other_ns.node_id = nodes.id AND other_ns.source_id <> ?) AS is_sole_source", sourceID, sourceID).
			Where("hash IN ?", hashes[start:end]).Scan(&chunkRows).Error; err != nil {
			return nil, nil, fmt.Errorf("read existing node hashes: %w", err)
		}
		rows = append(rows, chunkRows...)
	}
	{
		for _, r := range rows {
			if r.IsArchived {
				retired[r.Hash] = struct{}{}
			} else {
				existing[r.Hash] = struct{}{}
				if r.IsSoleSource {
					soleSource[r.Hash] = struct{}{}
				}
			}
		}
	}

	// Current pool pressure, keyed the way the rules reason about it. Exclude
	// only nodes mapped solely to THIS source: their slots free up when the
	// replacement snapshot passes, while shared nodes stay active and keep
	// occupying capacity (audit R14/C-02).
	var epRows []struct {
		Server string
		Port   int
		N      int
	}
	// Retired nodes are not current pressure: counting them let dead entries
	// hold endpoint slots against live nodes for good.
	if err := u.db.WithContext(ctx).Model(&model.Node{}).
		Where("archived_at IS NULL AND id NOT IN (SELECT node_id FROM node_sources WHERE source_id = ? AND NOT EXISTS (SELECT 1 FROM node_sources other_ns WHERE other_ns.node_id = node_sources.node_id AND other_ns.source_id <> ?))", sourceID, sourceID).
		Select("server, port, count(*) as n").Group("server, port").Scan(&epRows).Error; err != nil {
		return nil, nil, fmt.Errorf("read endpoint counts: %w", err)
	}
	epCount := make(map[string]int, len(epRows))
	for _, r := range epRows {
		epCount[endpointKey(r.Server, r.Port)] += r.N
	}
	// Protocol pressure uses the same sole-source exclusion so this source's
	// own zero-yield nodes, which the replacement snapshot removes, do not
	// count against the quota and deadlock rotation (audit R14/C-03).
	var protoRows []struct {
		Protocol string
		N        int
	}
	if err := u.db.WithContext(ctx).Model(&model.Node{}).
		Where("archived_at IS NULL AND id NOT IN (SELECT node_id FROM node_sources WHERE source_id = ? AND NOT EXISTS (SELECT 1 FROM node_sources other_ns WHERE other_ns.node_id = node_sources.node_id AND other_ns.source_id <> ?))", sourceID, sourceID).
		Select("protocol, count(*) as n").Group("protocol").Scan(&protoRows).Error; err != nil {
		return nil, nil, fmt.Errorf("read protocol counts: %w", err)
	}
	protoCount := make(map[string]int, len(protoRows))
	for _, r := range protoRows {
		protoCount[r.Protocol] = r.N
	}

	// Restore sole-source occupancy before admission so feed order cannot let a
	// new node consume a slot before its retained replacement is seen (audit
	// R15/C-01).
	restored := make(map[string]struct{}, len(incoming))
	for _, p := range incoming {
		if _, ok := restored[p.hash]; ok {
			continue
		}
		restored[p.hash] = struct{}{}
		if _, ok := soleSource[p.hash]; !ok {
			continue
		}
		if _, ok := existing[p.hash]; !ok {
			continue
		}
		epCount[endpointKey(p.server, p.port)]++
		protoCount[p.protocol]++
	}

	// Reserve quota for sole-source old nodes whose endpoint still appears
	// in the snapshot but whose exact hash does not (credential rotation,
	// skipped/unusable entry, DNS-failed host): if the replacement is
	// gate-rejected, the prune pass protects the old mapping, so its slot
	// must not be spendable by an unrelated new node earlier in feed order
	// (F04). A replacement admitted at the endpoint consumes the
	// reservation instead of new quota; a truly removed endpoint reserves
	// nothing and its slot frees for the snapshot.
	type reservation struct {
		endpoint string
		protocol string
		consumed bool
	}
	var reservations []reservation
	{
		var oldSole []struct {
			Hash     string
			Server   string
			Port     int
			Protocol string
		}
		if err := u.db.WithContext(ctx).Raw(
			"SELECT n.hash, n.server, n.port, n.protocol FROM nodes n"+
				" JOIN node_sources ns ON ns.node_id = n.id"+
				" WHERE ns.source_id = ? AND n.archived_at IS NULL"+
				" AND NOT EXISTS (SELECT 1 FROM node_sources other_ns"+
				" WHERE other_ns.node_id = n.id AND other_ns.source_id <> ?)",
			sourceID, sourceID).Scan(&oldSole).Error; err != nil {
			return nil, nil, fmt.Errorf("read sole-source nodes: %w", err)
		}
		incomingHashes := make(map[string]struct{}, len(incoming))
		newAtEndpoint := make(map[string]struct{}, len(incoming))
		for _, p := range incoming {
			incomingHashes[p.hash] = struct{}{}
			if _, ok := existing[p.hash]; ok {
				continue
			}
			if _, ok := retired[p.hash]; ok {
				continue
			}
			newAtEndpoint[endpointKey(p.server, p.port)] = struct{}{}
		}
		for _, old := range oldSole {
			if _, retained := incomingHashes[old.Hash]; retained {
				continue // exact retention already restored above
			}
			ep := endpointKey(old.Server, old.Port)
			_, skipped := skippedProtected[ep]
			_, replacement := newAtEndpoint[ep]
			dnsFailed := reserved[pailyfetchnode.NormalizeIdentityServer(old.Server)] == "failed"
			if !skipped && !replacement && !dnsFailed {
				continue
			}
			protoCount[old.Protocol]++
			epCount[ep]++
			reservations = append(reservations, reservation{endpoint: ep, protocol: old.Protocol})
		}
	}

	out := make([]parsedNode, 0, len(incoming))
	var rejected []parsedNode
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
			rejected = append(rejected, p)
			continue
		}
		k := endpointKey(p.server, p.port)
		// A replacement at a reserved endpoint transfers the old node's
		// slot instead of spending new quota (F04).
		resIdx := -1
		for i := range reservations {
			if !reservations[i].consumed && reservations[i].endpoint == k {
				resIdx = i
				break
			}
		}
		effectiveProto := protoCount[p.protocol]
		if resIdx >= 0 && reservations[resIdx].protocol == p.protocol {
			effectiveProto--
		}
		if zeroYieldProtocols[p.protocol] && effectiveProto >= zeroQuota {
			droppedProto++
			rejected = append(rejected, p)
			continue
		}
		effectiveEP := epCount[k]
		if resIdx >= 0 {
			effectiveEP--
		}
		if effectiveEP >= maxPerEndpoint {
			droppedEP++
			rejected = append(rejected, p)
			continue
		}
		if resIdx >= 0 {
			reservations[resIdx].consumed = true
			// The reservation already counted this slot in protoCount
			// (old protocol) and epCount; only a protocol change moves
			// the protocol occupancy to the replacement.
			if reservations[resIdx].protocol != p.protocol {
				protoCount[reservations[resIdx].protocol]--
				protoCount[p.protocol]++
			}
		} else {
			epCount[k]++
			protoCount[p.protocol]++
		}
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
	return out, rejected, nil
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
const (
	// dnsBatchTimeout bounds the whole hostname resolution batch so 20k
	// hostnames cannot stall ingest for 15+ minutes. It also stays well below
	// the inbox claim lease.
	dnsBatchTimeout  = 30 * time.Second
	dnsLookupTimeout = 1500 * time.Millisecond
	// dnsMaxHosts caps distinct hostnames looked up per batch; overflow names
	// fail closed (class "failed") instead of being admitted unchecked.
	dnsMaxHosts = 4096
)

func reservedHosts(ctx context.Context, hosts []string) map[string]string {
	return reservedHostsWithTimeout(ctx, hosts, dnsBatchTimeout)
}

func reservedHostsWithTimeout(ctx context.Context, hosts []string, batchTimeout time.Duration) map[string]string {
	// Seed every host as failed: any lookup not completed (timeout, batch
	// deadline, or beyond dnsMaxHosts) is fail-closed and protects old mappings.
	out := make(map[string]string, len(hosts))
	unique := make([]string, 0, min(len(hosts), dnsMaxHosts))
	for _, h := range hosts {
		out[h] = "failed"
	}
	seen := make(map[string]struct{}, len(out))
	for _, h := range hosts {
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		if len(unique) < dnsMaxHosts {
			unique = append(unique, h)
		}
	}
	if len(unique) == 0 {
		return out
	}

	batchCtx, cancel := context.WithTimeout(ctx, batchTimeout)
	defer cancel()
	type verdict struct {
		host  string
		class string
	}
	const workerCount = 32
	jobs := make(chan string)
	results := make(chan verdict, len(unique))
	var wg sync.WaitGroup
	workers := min(workerCount, len(unique))
	for i := 0; i < workers; i++ {
		wg.Add(1)
		// safe.Go: a resolver panic must fail this host closed (seeded
		// "failed"), not crash the process (reaudit5 M1). wg.Done is
		// deferred inside, so it still runs while the panic unwinds.
		safe.Go("node-reserved-hosts-dns", func() {
			defer wg.Done()
			for {
				select {
				case <-batchCtx.Done():
					return
				case host, ok := <-jobs:
					if !ok {
						return
					}
					rctx, rcancel := context.WithTimeout(batchCtx, dnsLookupTimeout)
					addrs, err := lookupHost(rctx, host)
					rcancel()
					class := "failed"
					if err == nil && len(addrs) > 0 {
						class = "" // passed unless an answer is in reserved space
						for _, a := range addrs {
							if IsUnroutableServer(a) {
								class = "reserved"
								break
							}
						}
					}
					select {
					case results <- verdict{host: host, class: class}:
					case <-batchCtx.Done():
						return
					}
				}
			}
		})
	}
	safe.Go("node-reserved-hosts-feed", func() {
		defer close(jobs)
	loop:
		for _, h := range unique {
			select {
			case jobs <- h:
			case <-batchCtx.Done():
				break loop
			}
		}
	})
	safe.Go("node-reserved-hosts-close", func() { wg.Wait(); close(results) })

	for {
		select {
		case v, ok := <-results:
			if !ok {
				return out
			}
			if v.class == "" {
				delete(out, v.host)
			} else {
				out[v.host] = v.class
			}
		case <-batchCtx.Done():
			// Do not wait on workers: results is fully buffered and workers
			// observe batchCtx, so nothing blocks or leaks.
			return out
		}
	}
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
	// Strip an IPv6 zone (fe80::1%eth0): ParseIP rejects zones, which used
	// to let zoned literals slip past every range check (R13/C-06). Only
	// strip when the prefix really is an IP literal.
	if i := strings.LastIndexByte(s, '%'); i >= 0 && net.ParseIP(s[:i]) != nil {
		s = s[:i]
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
		isSiteLocalV6(ip) ||
		isReservedV6(ip)
}

// isReservedV4 reports IPv4 ranges the dialer must never reach beyond the
// stdlib checks: 0.0.0.0/8 ("this network" — only 0.0.0.0 itself is caught by
// IsUnspecified, so 0.1.2.3 slipped through, audit R11/A13; To4 also catches
// the IPv4-mapped ::ffff:0.x form), the 240.0.0.0/4 reserved block
// (including 255.255.255.255 broadcast) and 198.18.0.0/15, the benchmark
// range some intranets route.
func isReservedV4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4[0] == 0 {
		return true
	}
	if v4[0] >= 240 {
		return true
	}
	if v4[0] == 198 && (v4[1] == 18 || v4[1] == 19) {
		return true
	}
	// Documentation / special-purpose ranges that can never be dialled:
	// 192.0.0.0/24, TEST-NET-1/2/3 (R13/C-06).
	if v4[0] == 192 && v4[1] == 0 && (v4[2] == 0 || v4[2] == 2) {
		return true
	}
	if v4[0] == 198 && v4[1] == 51 && v4[2] == 100 {
		return true
	}
	return v4[0] == 203 && v4[1] == 0 && v4[2] == 113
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

// isReservedV6 reports IPv6 documentation (2001:db8::/32), discard-only
// (100::/64) and the IPv4-embedding transition ranges: NAT64 well-known
// 64:ff9b::/96 and local-use 64:ff9b:1::/48, 6to4 2002::/16 and Teredo
// 2001:0000::/32. The embedded IPv4 is the real destination a translator
// or relay would dial, so 64:ff9b::a9fe:a9fe reaches the link-local
// metadata address while looking like a public IPv6 literal; the whole
// prefixes are refused rather than only private embeddings, since none
// of them is a dialable node endpoint in its own right (reaudit3
// storage low-8).
func isReservedV6(ip net.IP) bool {
	if ip.To4() != nil {
		return false
	}
	v6 := ip.To16()
	if v6 == nil {
		return false
	}
	if v6[0] == 0x20 && v6[1] == 0x01 && v6[2] == 0x0d && v6[3] == 0xb8 {
		return true
	}
	// NAT64: the whole 64:ff9b::/32 head (well-known /96, local-use
	// 64:ff9b:1::/48, and the unassigned remainder) is refused.
	if v6[0] == 0x00 && v6[1] == 0x64 && v6[2] == 0xff && v6[3] == 0x9b {
		return true
	}
	// 6to4 2002::/16.
	if v6[0] == 0x20 && v6[1] == 0x02 {
		return true
	}
	// Teredo 2001:0000::/32 (not all of 2001::/16).
	if v6[0] == 0x20 && v6[1] == 0x01 && v6[2] == 0 && v6[3] == 0 {
		return true
	}
	return v6[0] == 0x01 && v6[1] == 0x00 &&
		v6[2] == 0 && v6[3] == 0 && v6[4] == 0 && v6[5] == 0 && v6[6] == 0 && v6[7] == 0
}
