package handler

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// ConsistencyHandler serves the referential-consistency patrol: count-only
// orphan checks over every child→parent pair the schema implies but does
// not enforce with foreign keys (verify 8-6). It never writes; its job is
// to make silent orphan accumulation visible before constraints are added.
type ConsistencyHandler struct {
	db *gorm.DB
}

func NewConsistencyHandler(db *gorm.DB) *ConsistencyHandler {
	return &ConsistencyHandler{db: db}
}

// orphanPair is one child column → parent key relationship.
type orphanPair struct {
	name  string
	query string
	// args, when set, binds query parameters at execution time (F1-4:
	// timestamps come from Go, not PostgreSQL's now()).
	args func() []any
}

func pairArgs(pair orphanPair) []any {
	if pair.args == nil {
		return nil
	}
	return pair.args()
}

const zeroUUID = "00000000-0000-0000-0000-000000000000"

var orphanPairs = []orphanPair{
	{"node_sources.node_id", `SELECT count(*) FROM node_sources c LEFT JOIN nodes p ON p.id = c.node_id WHERE p.id IS NULL`, nil},
	{"node_sources.source_id", `SELECT count(*) FROM node_sources c LEFT JOIN sources p ON p.id = c.source_id WHERE p.id IS NULL`, nil},
	{"source_fetch_histories.source_id", `SELECT count(*) FROM source_fetch_histories c LEFT JOIN sources p ON p.id = c.source_id WHERE p.id IS NULL`, nil},
	{"node_initial_checks.node_id", `SELECT count(*) FROM node_initial_checks c LEFT JOIN nodes p ON p.id = c.node_id WHERE p.id IS NULL`, nil},
	{"node_deep_checks.node_id", `SELECT count(*) FROM node_deep_checks c LEFT JOIN nodes p ON p.id = c.node_id WHERE p.id IS NULL`, nil},
	{"node_initial_checks.check_run_id", `SELECT count(*) FROM node_initial_checks c LEFT JOIN checker_runs p ON p.id = c.check_run_id WHERE p.id IS NULL AND c.check_run_id <> '` + zeroUUID + `'`, nil},
	{"node_deep_checks.check_run_id", `SELECT count(*) FROM node_deep_checks c LEFT JOIN checker_runs p ON p.id = c.check_run_id WHERE p.id IS NULL AND c.check_run_id <> '` + zeroUUID + `'`, nil},
	// A live-leased urgent row deliberately outlives its deleted node
	// as the lease tombstone (reaudit5 concurrency L3); only expired
	// or unleased rows without a node are orphans.
	{"urgent_checks.node_id", `SELECT count(*) FROM urgent_checks c LEFT JOIN nodes p ON p.id = c.node_id WHERE p.id IS NULL AND (c.run_id IS NULL OR c.lease_until IS NULL OR c.lease_until < ?)`, func() []any { return []any{time.Now().UTC()} }},
	// A leased urgent row's run lands only at submission time, so only
	// expired leases with a run id can be orphans.
	{"urgent_checks.run_id", `SELECT count(*) FROM urgent_checks c LEFT JOIN checker_runs p ON p.id = c.run_id WHERE p.id IS NULL AND c.run_id IS NOT NULL AND (c.lease_until IS NULL OR c.lease_until < ?)`, func() []any { return []any{time.Now().UTC()} }},
	{"check_works.run_id", `SELECT count(*) FROM check_works c LEFT JOIN checker_runs p ON p.id = c.run_id WHERE p.id IS NULL`, nil},
	{"node_tag_scores.node_id", `SELECT count(*) FROM node_tag_scores c LEFT JOIN nodes p ON p.id = c.node_id WHERE p.id IS NULL`, nil},
	{"node_time_health.node_id", `SELECT count(*) FROM node_time_health c LEFT JOIN nodes p ON p.id = c.node_id WHERE p.id IS NULL`, nil},
	{"nodes.cf_account_id", `SELECT count(*) FROM nodes c LEFT JOIN cf_accounts p ON p.id = c.cf_account_id WHERE p.id IS NULL AND c.cf_account_id IS NOT NULL`, nil},
	{"worker_health_history.worker_id", `SELECT count(*) FROM worker_health_history c LEFT JOIN worker_health p ON p.worker_id = c.worker_id WHERE p.worker_id IS NULL`, nil},
}

// Get handles GET /api/v1/observability/consistency.
func (h *ConsistencyHandler) Get(c *gin.Context) {
	counts := make(map[string]int64, len(orphanPairs))
	var total int64
	for _, pair := range orphanPairs {
		var n int64
		if err := h.db.WithContext(c.Request.Context()).Raw(pair.query, pairArgs(pair)...).Scan(&n).Error; err != nil {
			log.Error().Err(err).Str("pair", pair.name).Msg("consistency patrol query failed")
			c.JSON(http.StatusInternalServerError, gin.H{"error": "query failed"})
			return
		}
		counts[pair.name] = n
		total += n
	}
	var duplicateSourceGroups int64
	const duplicateSourceGroupsQuery = `SELECT count(*) FROM (
		SELECT 1 FROM sources
		WHERE content_hash <> ''
		GROUP BY type, content_hash
		HAVING count(*) > 1
	) duplicate_groups`
	if err := h.db.WithContext(c.Request.Context()).Raw(duplicateSourceGroupsQuery).Scan(&duplicateSourceGroups).Error; err != nil {
		log.Error().Err(err).Msg("consistency duplicate source groups query failed")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "query failed"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"orphans":                 counts,
		"total":                   total,
		"duplicate_source_groups": duplicateSourceGroups,
		// Deliberately not patrolled: source traffic tables (retention
		// contract undecided) and fetch-history inbox ids (processed
		// inbox rows expire after 7 days by design).
		"not_patrolled": []string{"source_traffic_stats.source_id", "source_traffic_daily.source_id", "source_fetch_histories.inbox_id"},
	})
}
