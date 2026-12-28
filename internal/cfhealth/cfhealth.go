// Package cfhealth answers one question for the CF module: is an account's
// Worker currently backed by a living node pool?
//
// The verdict is derived from the node pool, never from probing the Worker URL
// directly: after the SNI blacklist era a direct dial to workers.dev/dpdns.org
// is RST even when the client path works, so a probe would report every healthy
// account as dead.
//
// It lives in its own package because two callers need the same rule: the panel
// endpoint (operator-initiated recompute) and the checker cycle (automatic
// refresh once the alive flags have settled). Two copies of the rule would drift
// apart, and a drifted health flag sends the operator hunting the wrong fault.
package cfhealth

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// ErrNoWorkerHost means the account has neither an ownership link nor a usable
// worker_url, so its nodes cannot be identified at all. Callers must report it
// as a configuration problem (400), not as a server fault: every other error
// from ComputeAccount is a database failure.
var ErrNoWorkerHost = errors.New("cfhealth: worker_url has no host")

// Account health values stored in cf_accounts.health.
//
// The verdict answers one operational question: can this account serve clients
// right now, and if not, what should the operator do? Four answers, four
// different actions. The earlier rule was a bare alive/total ratio, which
// reported "degraded" for a pool that had merely accumulated archived-but-
// retained dead rows -- and since dead rows are deliberately kept (the unique
// hash index must keep blocking re-ingestion), that verdict was permanent and
// carried no information. Measured 2026-11-25: C reported degraded at 254/504
// while its quota stood at 8% and 24/24 sampled entries completed a real
// WebSocket upgrade.
const (
	OK        = "ok"        // enough live entries to serve, quota in hand
	Degraded  = "degraded"  // live entries exist but fewer than cf_account_min_alive
	Down      = "down"      // pool exists, nothing alive
	Exhausted = "exhausted" // pool is fine, the account has spent its daily quota
	Unknown   = "unknown"   // no nodes in the pool: no evidence either way
)

// DefaultMinAlive is how many live entries an account needs before it counts
// as OK. It is an absolute count, not a ratio: the pool's total is inflated by
// retained dead rows that will never come back, so a ratio measures bookkeeping
// rather than capacity. 100 sits comfortably above max_distribute (200) once
// the per-egress cap of 16 is applied, so a pool at or above it can fill a
// subscription even if a region is thin.
const DefaultMinAlive = 100

// HostOf pulls the host part of a worker URL for node matching. It
// parses with net/url: the previous prefix-strip returned "HTTPS" for
// an upper-case scheme and kept userinfo/IPv6 brackets (audit 5-10).
func HostOf(workerURL string) string {
	s := strings.TrimSpace(workerURL)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "//" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// LikePattern turns a host into a LIKE pattern that matches it literally
// inside a larger string. It must be used with ESCAPE '\'.
//
// Hostnames may contain an underscore and a mistyped URL may contain a percent
// sign, and LIKE reads both as wildcards: an account host with an underscore
// then matched every node whose host differed from it by one character, and the
// account's alive and total counts were wrong with nothing to show for it.
func LikePattern(host string) string {
	return "%" + escapeLike(host) + "%"
}

// suffixPattern matches host as a whole hostname or a dot-boundary suffix of
// one ("example.com" matches "a.example.com", never "notexample.com" or a
// remark containing the string). Used with ESCAPE '\\' (audit C8).
func suffixPattern(host string) string {
	return "%." + escapeLike(host)
}

func escapeLike(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '%', '_':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// countAliveTotal reads total and alive from ONE aggregate statement: two
// separate COUNTs could straddle a concurrent write and report alive > total
// (audit C7).
func countAliveTotal(db *gorm.DB, where string, args ...any) (alive, total int64, err error) {
	var row struct {
		Total int64 `gorm:"column:total"`
		Alive int64 `gorm:"column:alive"`
	}
	err = db.Raw("SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE alive = true) AS alive FROM nodes WHERE archived_at IS NULL AND ("+where+")", args...).Scan(&row).Error
	return row.Alive, row.Total, err
}

func jsonText(col, field, dialect string) string {
	if dialect == "sqlite" {
		return "CASE WHEN json_valid(" + col + ") THEN json_extract(" + col + ", '$." + field + "') END"
	}
	return "paily_safe_jsonb(" + col + ")->>'" + field + "'"
}

// ComputeAccount derives health from the node pool of one account, plus
// the account-level facts that the pool alone
// cannot express. accountID may be uuid.Nil when the caller only has a URL.
//
// Quota is checked before the pool: an exhausted account's nodes are all
// healthy and will still be dropped from distribution (cfquota filters them),
// so reporting Down or Degraded there would send the operator hunting a fault
// that is really a spent budget. This mirrors cfquota's own contract, which
// keeps quota out of node health precisely so a quota blip does not punish
// healthy nodes.
func ComputeAccount(db *gorm.DB, accountID uuid.UUID, workerURL string) (health string, alive, total int64, err error) {
	// Prefer the stored ownership link: a node is attributed by the host it
	// presents as SNI, which is not always the account's worker_url — a Pages
	// project serves a different hostname than the workers.dev URL. Matching
	// worker_url alone reported 0/0 with health "unknown" for an account whose
	// nodes were all attributed (observed 2026-12-11). The URL match stays as
	// the fallback for callers that only hold a URL (Compute).
	if accountID != uuid.Nil {
		if alive, total, err = countAliveTotal(db, "cf_account_id = ?", accountID); err != nil {
			return "", 0, 0, err
		}
		if total == 0 {
			return Unknown, 0, 0, nil
		}
	} else {
		host := strings.ToLower(HostOf(workerURL))
		if host == "" {
			return "", 0, 0, ErrNoWorkerHost
		}
		// Host-boundary matching (audit C8): the account host must BE the
		// node's server or SNI, or a dot-boundary parent of it. The old
		// substring LIKE over the whole raw JSON counted nodes whose name
		// or remark merely contained the host string.
		suffix := suffixPattern(host)
		dialect := db.Dialector.Name()
		rawServer := "lower(coalesce(nullif(" + jsonText("raw", "server", dialect) + ",''), ''))"
		// Include raw.host (the WS Host header) in the same precedence
		// NodeHost uses for ownership: a node presenting the Worker
		// only as Host was assigned to the account yet invisible to
		// this URL-only fallback (R10).
		sni := "lower(coalesce(nullif(" + jsonText("raw", "servername", dialect) + ",''), nullif(" +
			jsonText("raw", "sni", dialect) + ",''), nullif(" +
			jsonText("raw", "host", dialect) + ",''), ''))"
		where := `lower(server) = ? OR lower(server) LIKE ? ESCAPE '\'
			OR ` + rawServer + ` = ? OR ` + rawServer + ` LIKE ? ESCAPE '\'
			OR ` + sni + ` = ? OR ` + sni + ` LIKE ? ESCAPE '\'`
		if alive, total, err = countAliveTotal(db, where, host, suffix, host, suffix, host, suffix); err != nil {
			return "", 0, 0, err
		}
		if total == 0 {
			return Unknown, 0, 0, nil
		}
	}

	// Quota first: an exhausted account's nodes are healthy but unfilterable
	// into a subscription, and calling that "down" sends the operator after the
	// wrong fault.
	if accountID != uuid.Nil {
		spentAccounts, err := cfquota.Exhausted(db)
		if err != nil {
			return "", 0, 0, err
		}
		if _, spent := spentAccounts[accountID]; spent {
			return Exhausted, alive, total, nil
		}
	}
	if alive == 0 {
		return Down, alive, total, nil
	}
	threshold, err := minAlive(db)
	if err != nil {
		return "", 0, 0, err
	}
	if alive < int64(threshold) {
		return Degraded, alive, total, nil
	}
	return OK, alive, total, nil
}

// Missing or invalid configuration uses the default; a failed lookup must
// not overwrite the previous health with a verdict based on a guessed limit.
func minAlive(db *gorm.DB) (int, error) {
	var row model.Config
	if err := db.First(&row, "key = ?", "cf_account_min_alive").Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return DefaultMinAlive, nil
		}
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(row.Value))
	if err != nil || n < 0 {
		log.Warn().Msg("cfhealth: invalid minimum alive count; using default")
		return DefaultMinAlive, nil
	}
	return n, nil
}

// StoreHealth publishes only if the account still has its observed version.
// A legacy NULL timestamp scans into time.Time's zero value. Accept NULL only
// for that snapshot, then let GORM assign the first version on success.
func StoreHealth(db *gorm.DB, account model.CFAccount, health string, checkedAt time.Time) (bool, error) {
	q := db.Model(&model.CFAccount{}).Where("id = ?", account.ID)
	if account.UpdatedAt.IsZero() {
		q = q.Where("(updated_at IS NULL OR updated_at = ?)", account.UpdatedAt)
	} else {
		q = q.Where("updated_at = ?", account.UpdatedAt)
	}
	result := q.Updates(map[string]any{"health": health, "last_check_at": checkedAt})
	return result.RowsAffected == 1, result.Error
}

// RefreshAll recomputes health for every account in one pass.
//
// Called once per checker cycle, after the alive flags for that run have been
// written, so the panel stops depending on an operator pressing the check
// button. It issues no network request: the cost is one aggregate over the node
// table per account, which is why it can ride along on every round.
func RefreshAll(ctx context.Context, db *gorm.DB) (int, error) {
	var accounts []model.CFAccount
	if err := db.WithContext(ctx).Find(&accounts).Error; err != nil {
		return 0, err
	}
	now := time.Now()
	updated := 0
	for _, a := range accounts {
		health, _, _, err := ComputeAccount(db.WithContext(ctx), a.ID, a.WorkerURL)
		if err != nil {
			if !errors.Is(err, ErrNoWorkerHost) {
				return updated, err
			}
			// An empty worker_url is a configuration gap, not a cycle failure:
			// log it and keep refreshing the remaining accounts.
			log.Warn().Err(err).Str("account", a.Name).Msg("cfhealth: skip account")
			continue
		}
		stored, err := StoreHealth(db.WithContext(ctx), a, health, now)
		if err != nil {
			return updated, err
		}
		if stored {
			updated++
		}
	}
	return updated, nil
}
