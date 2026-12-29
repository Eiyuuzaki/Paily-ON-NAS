package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cfhealth"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	cfModuleConfigKey = "cf_module"
	cfQuotaDaily      = 100000
)

var cfAPIBaseURL = "https://api.cloudflare.com"

// CFHandler implements the CF module endpoints (hand-registered, not in
// the openapi spec - this is an opt-in advanced module).
type CFHandler struct {
	db *gorm.DB
	// rebuild, when set, refreshes the distribution cache after account
	// changes that alter which nodes may serve (enabled, node_hosts,
	// deletion). Nil-safe: tests construct the handler without it.
	rebuild func(context.Context)
}

func NewCFHandler(db *gorm.DB) *CFHandler { return &CFHandler{db: db} }

// SetRebuildTrigger wires the cache rebuild trigger (audit 5-11).
func (h *CFHandler) SetRebuildTrigger(fn func(context.Context)) { h.rebuild = fn }

func (h *CFHandler) triggerRebuild(ctx context.Context) {
	if h.rebuild != nil {
		h.rebuild(ctx)
	}
}

// tokenFileMu serialises token-file lifecycle operations (SetToken,
// DeleteAccount) across handler instances: without it a SetToken that had
// already read the account could rewrite the credential file after
// DeleteAccount removed it, resurrecting an orphan token (audit 6-3).
var tokenFileMu sync.Mutex

// cfModuleStateMu serialises Activate/Deactivate load-modify-save so a
// concurrent pair cannot resurrect a stale activated/repo_url pair.
var cfModuleStateMu sync.Mutex

type cfModuleState struct {
	Activated   bool   `json:"activated"`
	RepoURL     string `json:"repo_url"`
	ActivatedAt string `json:"activated_at,omitempty"`
}

// loadState reads the stored CF module state.
//
// A missing row is a normal "not activated yet"; a failed query is not, and used
// to be treated the same way - both left the zero value behind, so the panel
// reported activated:false and invited the operator to activate again, which
// overwrites repo_url. The two cases are separated here.
func (h *CFHandler) loadState(c *gin.Context) (cfModuleState, error) {
	st, _, err := h.loadStateExists(c)
	return st, err
}

func (h *CFHandler) loadStateExists(c *gin.Context) (cfModuleState, bool, error) {
	var st cfModuleState
	var rec model.Config
	err := h.db.WithContext(c).Where("key = ?", cfModuleConfigKey).First(&rec).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return st, false, nil
	}
	if err != nil {
		return st, false, fmt.Errorf("read %s: %w", cfModuleConfigKey, err)
	}
	if err := json.Unmarshal([]byte(rec.Value), &st); err != nil {
		return st, true, fmt.Errorf("parse %s: %w", cfModuleConfigKey, err)
	}
	return st, true, nil
}

func (h *CFHandler) saveState(c *gin.Context, st cfModuleState) error {
	b, _ := json.Marshal(st)
	return h.db.WithContext(c).Exec(
		"INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) "+
			"ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at",
		cfModuleConfigKey, string(b), time.Now()).Error
}

// Status handles GET /api/v1/cf/module.
func (h *CFHandler) Status(c *gin.Context) {
	st, err := h.loadState(c)
	if err != nil {
		response.InternalError(c, "failed to read cf module state")
		return
	}
	response.OK(c, gin.H{"activated": st.Activated, "repo_url": st.RepoURL})
}

// Activate handles POST /api/v1/cf/module/activate.
// Only stored; the repo URL is a provenance marker for the worker source,
// never fetched server-side (GitHub may be unreachable from the NAS).
func (h *CFHandler) Activate(c *gin.Context) {
	var req struct {
		RepoURL string `json:"repo_url"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.RepoURL) == "" {
		response.BadRequest(c, "repo_url is required")
		return
	}
	url := strings.TrimSpace(req.RepoURL)
	cfModuleStateMu.Lock()
	defer cfModuleStateMu.Unlock()
	if !strings.HasPrefix(url, "https://github.com/") {
		response.BadRequest(c, "repo_url must be a GitHub repository URL")
		return
	}
	st := cfModuleState{Activated: true, RepoURL: url, ActivatedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := h.saveState(c, st); err != nil {
		response.InternalError(c, "failed to save activation")
		return
	}
	response.OK(c, gin.H{"activated": true, "repo_url": url})
}

// Deactivate handles POST /api/v1/cf/module/deactivate.
func (h *CFHandler) Deactivate(c *gin.Context) {
	cfModuleStateMu.Lock()
	defer cfModuleStateMu.Unlock()
	st, exists, err := h.loadStateExists(c)
	if err != nil {
		response.InternalError(c, "failed to read cf module state")
		return
	}
	if !exists {
		// Never activated: do not insert an activated:false row that
		// masks the missing state.
		response.OK(c, gin.H{"activated": false})
		return
	}
	st.Activated = false
	if err := h.saveState(c, st); err != nil {
		response.InternalError(c, "failed to save state")
		return
	}
	response.OK(c, gin.H{"activated": false})
}

// ListAccounts handles GET /api/v1/cf/accounts.
func (h *CFHandler) ListAccounts(c *gin.Context) {
	var rows []model.CFAccount
	if err := h.db.WithContext(c).Order("created_at ASC").Find(&rows).Error; err != nil {
		response.InternalError(c, "failed to load accounts")
		return
	}
	response.OK(c, gin.H{"data": rows})
}

// cfCreateAccountReq is the writable subset of a CF account.
//
// Binding model.CFAccount directly let a client set id, health, last_check_at and
// created_at: BeforeCreate only fills the UUID when it is Nil, so an arbitrary id
// was kept, and a forged health value fed straight into the quota filtering that
// decides which accounts are eligible. UpdateAccount below already took this
// whitelist approach; Create simply had not been converted.
type cfCreateAccountReq struct {
	Name       string `json:"name"`
	Role       string `json:"role"`
	WorkerURL  string `json:"worker_url"`
	WorkerName string `json:"worker_name"`
	Subdomain  string `json:"subdomain"`
	NodeHosts  string `json:"node_hosts"`
	UUID       string `json:"uuid"`
	RepoURL    string `json:"repo_url"`
	Note       string `json:"note"`
	AccountTag string `json:"account_tag"`
	Enabled    *bool  `json:"enabled"`
}

// CreateAccount handles POST /api/v1/cf/accounts.
func (h *CFHandler) CreateAccount(c *gin.Context) {
	var body cfCreateAccountReq
	if err := c.ShouldBindJSON(&body); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}
	req := model.CFAccount{
		Name:       strings.TrimSpace(body.Name),
		Role:       body.Role,
		WorkerURL:  strings.TrimSpace(body.WorkerURL),
		WorkerName: strings.TrimSpace(body.WorkerName),
		Subdomain:  strings.TrimSpace(body.Subdomain),
		NodeHosts:  strings.TrimSpace(body.NodeHosts),
		UUID:       strings.TrimSpace(body.UUID),
		RepoURL:    strings.TrimSpace(body.RepoURL),
		Note:       strings.TrimSpace(body.Note),
		AccountTag: strings.TrimSpace(body.AccountTag),
		Enabled:    true, // default lives here, not in a DB default (audit 8-1)
	}
	if body.Enabled != nil {
		req.Enabled = *body.Enabled
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		response.BadRequest(c, "name is required")
		return
	}
	role, err := normalizeCFRole(req.Role)
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	req.Role = role
	if req.Health == "" {
		req.Health = "unknown"
	}
	// A10: creation and ownership convergence share one transaction,
	// like the node_hosts update path: a new account's matching nodes
	// must be owned (and, when disabled, excluded) immediately, not
	// from the next checker round.
	if err := h.db.WithContext(c).Transaction(func(tx *gorm.DB) error {
		if err := cfhealth.LockAssignmentsTx(tx); err != nil {
			return err
		}
		if err := tx.Create(&req).Error; err != nil {
			return err
		}
		_, err := cfhealth.ConvergeAssignmentsTx(tx)
		return err
	}); err != nil {
		response.InternalError(c, "failed to create account")
		return
	}
	h.triggerRebuild(c.Request.Context())
	response.OK(c, req)
}

func normalizeCFRole(role string) (string, error) {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		role = "backup"
	}
	switch role {
	case "primary":
		return "main", nil
	case "main", "backup", "asset":
		return role, nil
	default:
		return "", fmt.Errorf("invalid role")
	}
}

// UpdateAccount handles PUT /api/v1/cf/accounts/{id}.
func (h *CFHandler) UpdateAccount(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.BadRequest(c, "invalid id")
		return
	}
	var row model.CFAccount
	if err := h.db.WithContext(c).First(&row, "id = ?", id).Error; err != nil {
		// Only a genuine miss is a 404; a database failure reported as
		// "account not found" sends the operator hunting the wrong fault
		// (audit 6-10).
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "account not found")
		} else {
			log.Error().Err(err).Str("account", id.String()).Msg("cf: read account failed")
			response.InternalError(c, "failed to read account")
		}
		return
	}
	var req struct {
		Name       *string `json:"name"`
		Role       *string `json:"role"`
		WorkerURL  *string `json:"worker_url"`
		WorkerName *string `json:"worker_name"`
		Subdomain  *string `json:"subdomain"`
		NodeHosts  *string `json:"node_hosts"`
		UUID       *string `json:"uuid"`
		RepoURL    *string `json:"repo_url"`
		Enabled    *bool   `json:"enabled"`
		Note       *string `json:"note"`
		AccountTag *string `json:"account_tag"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid request body")
		return
	}
	// Write only the columns the request actually mentions.
	//
	// This was First -> mutate -> Save(&row), and Save writes every column from
	// the snapshot read above. CheckAccount updates health and last_check_at
	// concurrently, so editing a note while a check was running quietly restored
	// the pre-check health value; the quota filtering that decides which accounts
	// are eligible then acted on that stale verdict, with nothing in the log to
	// show it had been rolled back. No transaction and no version column, so the
	// later write simply won.
	enabledChanged, hostsChanged, tagChanged := false, false, false
	updates := map[string]any{}
	if req.Name != nil {
		// Mirror CreateAccount: a name is required, and the stored form
		// is trimmed. Accepting "" here let an edit blank the label the
		// create path insists on (R11).
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			response.BadRequest(c, "name is required")
			return
		}
		row.Name = name
		updates["name"] = row.Name
	}
	if req.Role != nil {
		role, roleErr := normalizeCFRole(*req.Role)
		if roleErr != nil {
			response.BadRequest(c, roleErr.Error())
			return
		}
		row.Role = role
		updates["role"] = row.Role
	}
	if req.WorkerURL != nil {
		row.WorkerURL = strings.TrimSpace(*req.WorkerURL)
		updates["worker_url"] = row.WorkerURL
	}
	if req.WorkerName != nil {
		row.WorkerName = strings.TrimSpace(*req.WorkerName)
		updates["worker_name"] = row.WorkerName
	}
	if req.Subdomain != nil {
		row.Subdomain = strings.TrimSpace(*req.Subdomain)
		updates["subdomain"] = row.Subdomain
	}
	if req.NodeHosts != nil {
		row.NodeHosts = strings.TrimSpace(*req.NodeHosts)
		updates["node_hosts"] = row.NodeHosts
	}
	if req.UUID != nil {
		row.UUID = strings.TrimSpace(*req.UUID)
		updates["uuid"] = row.UUID
	}
	if req.RepoURL != nil {
		row.RepoURL = strings.TrimSpace(*req.RepoURL)
		updates["repo_url"] = row.RepoURL
	}
	if req.Enabled != nil {
		row.Enabled = *req.Enabled
		updates["enabled"] = row.Enabled
	}
	if req.Note != nil {
		row.Note = strings.TrimSpace(*req.Note)
		updates["note"] = row.Note
	}
	if req.AccountTag != nil {
		row.AccountTag = strings.TrimSpace(*req.AccountTag)
		updates["account_tag"] = row.AccountTag
	}
	if len(updates) > 0 {
		// Re-read under the write lock: the initial response snapshot may be
		// stale after another editor changes node_hosts (audit D-21).
		err := h.db.WithContext(c).Transaction(func(tx *gorm.DB) error {
			if err := cfhealth.LockAssignmentsTx(tx); err != nil {
				return err
			}
			lock := tx
			if tx.Dialector.Name() == "postgres" {
				lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			var current model.CFAccount
			if err := lock.Select("id, enabled, node_hosts, account_tag").
				First(&current, "id = ?", id).Error; err != nil {
				return err
			}
			enabledChanged = req.Enabled != nil && row.Enabled != current.Enabled
			hostsChanged = req.NodeHosts != nil && row.NodeHosts != current.NodeHosts
			tagChanged = req.AccountTag != nil && row.AccountTag != current.AccountTag
			// Existence is already proven by the locked First above; a
			// same-value UPDATE reports RowsAffected differently across
			// dialects, so it cannot double as the not-found signal.
			if err := tx.Model(&model.CFAccount{}).Where("id = ?", id).
				Updates(updates).Error; err != nil {
				return err
			}
			if hostsChanged {
				// A failed convergence must also undo the host edit (audit D-21).
				if _, err := cfhealth.ConvergeAssignmentsTx(tx); err != nil {
					return err
				}
			}
			if tagChanged {
				// Drop the cached usage reading in the same transaction:
				// a post-commit delete failure would leave the old
				// account's reading readable with no retry trigger
				// (a same-tag retry no longer counts as a change).
				if err := tx.Where("key = ?", cfquota.CacheKey(id)).Delete(&model.Config{}).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.NotFound(c, "account not found")
			} else {
				response.InternalError(c, "failed to save account")
			}
			return
		}
	}
	if enabledChanged || hostsChanged {
		// Enabled and node_hosts decide which nodes may serve and which
		// are Worker entries; the cache must not keep serving the old
		// answer until the next checker round (audit 5-11).
		h.triggerRebuild(c.Request.Context())
	}
	// Re-read so the response reflects concurrent edits to other fields,
	// not the pre-update snapshot overlaid with this request.
	var fresh model.CFAccount
	if err := h.db.WithContext(c).First(&fresh, "id = ?", id).Error; err == nil {
		row = fresh
	}
	response.OK(c, row)
}

// DeleteAccount handles DELETE /api/v1/cf/accounts/{id}.
func (h *CFHandler) DeleteAccount(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.BadRequest(c, "invalid id")
		return
	}
	tokenFileMu.Lock()
	defer tokenFileMu.Unlock()
	// Stage the credential before deleting the row: unlinking it first loses
	// the only local copy if the transaction fails. Keep the lifecycle lock
	// through restoration or disposal so SetToken cannot race (audit A-33).
	staged, err := stageTokenForDelete(id)
	if err != nil {
		log.Error().Err(err).Str("account", id.String()).Msg("cf: stage token file failed")
		response.InternalError(c, "failed to remove account token")
		return
	}
	// Delete the account before touching nodes, matching convergence's lock
	// order; rollback must not leave dangling owners or cached usage (audit D-02).
	err = h.db.WithContext(c).Transaction(func(tx *gorm.DB) error {
		if err := cfhealth.LockAssignmentsTx(tx); err != nil {
			return err
		}
		res := tx.Delete(&model.CFAccount{}, "id = ?", id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if err := tx.Model(&model.Node{}).
			Where("cf_account_id = ?", id).Update("cf_account_id", nil).Error; err != nil {
			return err
		}
		if _, err := cfhealth.ConvergeAssignmentsTx(tx); err != nil {
			return err
		}
		return tx.Where("key = ?", cfquota.CacheKey(id)).Delete(&model.Config{}).Error
	})
	if err != nil {
		if staged {
			if restoreErr := restoreStagedToken(id); restoreErr != nil {
				log.Error().Err(restoreErr).Str("account", id.String()).Msg("cf: restore staged token failed")
			}
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "account not found")
		} else {
			response.InternalError(c, "failed to delete account")
		}
		return
	}
	// The deletion is committed; a disposal failure must not report rollback.
	// Startup recovery removes the remaining staged credential (audit A-33).
	if staged {
		if discardErr := discardStagedToken(id); discardErr != nil {
			log.Error().Err(discardErr).Str("account", id.String()).Msg("cf: discard staged token failed")
		}
	}
	h.triggerRebuild(c.Request.Context())
	response.OK(c, gin.H{"deleted": true})
}

// CheckAccount derives account health from local node and quota records.
func (h *CFHandler) CheckAccount(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.BadRequest(c, "invalid id")
		return
	}
	var row model.CFAccount
	db := h.db.WithContext(c.Request.Context())
	if err := db.First(&row, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "account not found")
		} else {
			log.Error().Err(err).Msg("cf: account lookup failed")
			response.InternalError(c, "failed to read account")
		}
		return
	}
	// 健康判定 = 节点池聚合（语义正确：号是节点池的容器，节点活即号活）。
	// 直连 WorkerURL 探测在 SNI 黑名单时代不可信（GFW 封 workers.dev/dpdns.org，
	// 客户端走 ECH 能通但直连必 RST），只作辅助信号。
	// 规则本身在 cfhealth 包里：checker 每轮用同一个函数刷新，避免两处口径漂移。
	health, aliveCnt, totalCnt, err := cfhealth.ComputeAccount(db, row.ID, row.WorkerURL)
	if err != nil {
		// 空 worker_url 会让 LIKE 变成 '%%'，把整池节点算到这个号头上——这是配置问题。
		// 其余错误来自数据库，必须报 500，否则运维会去改配置而不是查库。
		if errors.Is(err, cfhealth.ErrNoWorkerHost) {
			response.BadRequest(c, "worker_url is not configured for this account")
			return
		}
		log.Error().Err(err).Str("account", id.String()).Msg("cf: compute account health failed")
		response.InternalError(c, "failed to compute account health")
		return
	}
	now := time.Now()
	// Version guard (audit 6-2): if the account configuration changed
	// while health was being computed, this verdict describes the old
	// configuration — discard it instead of overwriting newer state.
	stored, err := cfhealth.StoreHealth(db, row, health, now)
	if err != nil {
		response.InternalError(c, "failed to record health")
		return
	}
	if !stored {
		log.Debug().Str("account", id.String()).Msg("cf: discarded health result; account changed during check")
		response.OK(c, gin.H{"id": id, "discarded": true})
		return
	}
	response.OK(c, gin.H{"id": id, "health": health, "node_alive": aliveCnt, "node_total": totalCnt, "checked_at": now})
}

// echEnabledValue matches the distribution's integer parsing and default of 1.
func echEnabledValue(raw string) bool {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	return err != nil || value != 0
}

// Summary handles GET /api/v1/cf/summary - aggregates pool stats,
// per-account node counts, probe burn and quota countdown for the panel.
func (h *CFHandler) Summary(c *gin.Context) {
	// 1. accounts
	var accounts []model.CFAccount
	if err := h.db.WithContext(c).Order("created_at ASC").Find(&accounts).Error; err != nil {
		// An empty account list is what an undeployed module looks like. A
		// database fault must not be able to put that picture on the panel.
		log.Warn().Err(err).Msg("cf summary: account query failed")
		response.InternalError(c, "failed to query accounts")
		return
	}

	type accInfo struct {
		model.CFAccount
		NodeAlive int `json:"node_alive"`
		NodeTotal int `json:"node_total"`
	}
	// One aggregate for the whole fleet instead of two COUNTs per account. The
	// summary used to issue 2×len(accounts) round-trips and fail the entire page
	// if any single one errored; ownership follows the stored cf_account_id, the
	// same link cfhealth uses.
	type accCount struct {
		AccountID uuid.UUID `gorm:"column:cf_account_id"`
		Alive     int64     `gorm:"column:alive"`
		Total     int64     `gorm:"column:total"`
	}
	var counts []accCount
	if err := h.db.WithContext(c).Raw(`
SELECT cf_account_id, count(*) FILTER (WHERE alive) AS alive, count(*) AS total
FROM nodes
WHERE archived_at IS NULL AND cf_account_id IS NOT NULL
GROUP BY cf_account_id`).Scan(&counts).Error; err != nil {
		log.Warn().Err(err).Msg("cf summary: account node counts failed")
		response.InternalError(c, "failed to count account nodes")
		return
	}
	countByAccount := make(map[uuid.UUID]accCount, len(counts))
	for _, r := range counts {
		countByAccount[r.AccountID] = r
	}
	infos := make([]accInfo, 0, len(accounts))
	cfAlive, cfTotal := 0, 0
	for _, a := range accounts {
		// An account with no attributed nodes is absent from the aggregate, which
		// is the same 0/0 the per-account query reported.
		cnt := countByAccount[a.ID]
		info := accInfo{CFAccount: a, NodeAlive: int(cnt.Alive), NodeTotal: int(cnt.Total)}
		cfAlive += info.NodeAlive
		cfTotal += info.NodeTotal
		infos = append(infos, info)
	}

	// Astra-18 / D-18: count initial and deep checks in the enabled-account
	// pool, matching quota_total. Rows approximate probe requests; analytics
	// total_today remains the ground truth where available.
	var probes int64
	// F1-4: bind the UTC day start from Go; date_trunc/AT TIME ZONE is
	// PostgreSQL-only.
	dayStart := time.Now().UTC()
	dayStart = time.Date(dayStart.Year(), dayStart.Month(), dayStart.Day(), 0, 0, 0, 0, time.UTC)
	if err := h.db.WithContext(c).Raw(
		"SELECT count(*) FROM ("+
			"SELECT node_id, checked_at FROM node_initial_checks UNION ALL "+
			// Deep rows inferred from a sibling never touched a Worker; only
			// direct measurements burn quota.
			"SELECT node_id, checked_at FROM node_deep_checks WHERE source = 'direct'"+
			") probe_checks JOIN nodes n ON n.id = probe_checks.node_id "+
			"JOIN cf_accounts a ON a.id = n.cf_account_id "+
			"WHERE a.enabled = true "+
			"AND probe_checks.checked_at >= ?", dayStart).Scan(&probes).Error; err != nil {
		// A failed count would otherwise be reported as a quiet day: zero probes.
		log.Warn().Err(err).Msg("cf summary: probe count failed")
		response.InternalError(c, "failed to count probes")
		return
	}
	// 3. quota reset = next UTC midnight
	now := time.Now().UTC()
	reset := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if !reset.After(now) {
		reset = reset.AddDate(0, 0, 1)
	}
	hoursLeft := reset.Sub(now).Hours()

	// 4. ech toggle
	var ech string
	if err := h.db.WithContext(c).Raw("SELECT value FROM configs WHERE key = 'ech_enabled'").Scan(&ech).Error; err != nil {
		// A failed read would otherwise report the toggle as off.
		log.Warn().Err(err).Msg("cf summary: ech toggle read failed")
		response.InternalError(c, "failed to read ech toggle")
		return
	}
	// CF 节点的出口地区分布（alive 且带 CF 特征的节点，按 region 统计）
	type regionRow struct {
		Region string `json:"region"`
		Cnt    int64  `json:"cnt"`
	}
	var regions []regionRow
	if err := h.db.WithContext(c).Raw(
		"SELECT CASE WHEN region IS NULL OR region = '' THEN '其他' ELSE region END AS region, COUNT(*) AS cnt FROM nodes " +
			// Same as above: the account link is the identity, not a host fragment.
			"WHERE alive = true AND archived_at IS NULL AND cf_account_id IS NOT NULL " +
			// GROUP BY 1 (the CASE), not GROUP BY region: the bare name
			// resolves to the input column, splitting NULL and '' into
			// two groups that both display as '其他' (R10).
			"GROUP BY 1 ORDER BY cnt DESC LIMIT 8").Scan(&regions).Error; err != nil {
		log.Warn().Err(err).Msg("cf summary: egress region query failed")
		response.InternalError(c, "failed to aggregate egress regions")
		return
	}
	// Disabled accounts serve nothing, so they must not inflate the pool's
	// quota: probes_today counts checks in the same enabled-account pool.
	enabledAccounts := 0
	for _, a := range accounts {
		if a.Enabled {
			enabledAccounts++
		}
	}
	response.OK(c, gin.H{
		"accounts":     infos,
		"cf_alive":     cfAlive,
		"cf_total":     cfTotal,
		"probes_today": probes,
		"quota_daily":  cfQuotaDaily,
		// Astra-18: initial and deep checks share the enabled-account pool's
		// quota; a single-account denominator would overstate their share.
		"quota_total":       cfQuotaDaily * enabledAccounts,
		"quota_reset_hours": math.Round(hoursLeft*10) / 10,
		"ech_enabled":       echEnabledValue(ech),
		"egress_regions":    regions,
	})
}

// selfCheckProxy is the proxy the proxied self-check path dials through.
// It defaults to the Docker bridge address and the mixed port of the local
// mihomo; a deployment that runs either elsewhere sets CF_SELFCHECK_PROXY.
func selfCheckProxy() string {
	if v := strings.TrimSpace(os.Getenv("CF_SELFCHECK_PROXY")); v != "" {
		return v
	}
	return "http://172.17.0.1:7890"
}

// cfTokenDir is where per-account Cloudflare Analytics tokens live.
// It is overridable so the container path matches the Compose bind mount: a
// hardcoded host path silently wrote into the container's ephemeral layer and
// the token was lost on every recreate.
func cfTokenDir() string {
	if dir := strings.TrimSpace(os.Getenv("CF_TOKEN_DIR")); dir != "" {
		return dir
	}
	// Default lives under the app directory so it lines up with the Compose
	// bind mount. Override with CF_TOKEN_DIR for a custom location.
	return "/app/tokens"
}

// cfTokenPath returns the token file path for one account. The id must already
// be a parsed UUID so it can never escape the token directory.
func cfTokenPath(id uuid.UUID) string {
	return filepath.Join(cfTokenDir(), id.String()+".token")
}

// syncTokenDir fsyncs the token directory so a rename/remove inside it
// survives a crash; rename alone is atomic for readers but not durable.
func syncTokenDir() error {
	// Best effort: callers invoke this after a successful rename/remove,
	// so a sync failure (e.g. filesystem without directory fsync) must
	// not report the already-committed change as failed.
	d, err := os.Open(cfTokenDir())
	if err != nil {
		return nil
	}
	defer d.Close()
	_ = d.Sync()
	return nil
}

// writeTokenFile replaces the token atomically and keeps 0600 permissions.
// The temp file is fsynced before the rename and the directory after it,
// so a crash cannot resurrect an empty/partial token or lose the rename
// (reaudit3 storage low-8).
func writeTokenFile(id uuid.UUID, token string) error {
	dir := cfTokenDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".token-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(strings.TrimSpace(token)); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, cfTokenPath(id)); err != nil {
		return err
	}
	return syncTokenDir()
}

// SetToken handles POST /api/v1/cf/accounts/{id}/token.
// Per-account Cloudflare Analytics token, written to a root-only file.
func (h *CFHandler) SetToken(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.BadRequest(c, "invalid id")
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.Token) == "" {
		response.BadRequest(c, "token is required")
		return
	}
	tokenFileMu.Lock()
	defer tokenFileMu.Unlock()
	// Re-check existence inside the lifecycle lock: a concurrent
	// DeleteAccount must not be followed by a token write for a gone
	// account (audit 6-3).
	var acc model.CFAccount
	if err := h.db.WithContext(c).First(&acc, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "account not found")
		} else {
			response.InternalError(c, "failed to read account")
		}
		return
	}
	existing, readErr := os.ReadFile(cfTokenPath(id))
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		// The prior state is unreadable: overwriting it would destroy the
		// only copy we could roll back to, and any later "rolled back"
		// claim would be unfounded (R1).
		log.Error().Err(readErr).Str("account", id.String()).Msg("cf: read existing token file failed")
		response.InternalError(c, "令牌状态未确认 (token state unconfirmed): existing token unreadable, check storage and reconfigure")
		return
	}
	sameToken := readErr == nil && strings.TrimSpace(string(existing)) == strings.TrimSpace(body.Token)
	if err := writeTokenFile(id, body.Token); err != nil {
		log.Error().Err(err).Str("account", id.String()).Msg("cf: write token file failed")
		response.InternalError(c, "failed to store account token")
		return
	}
	// A new token may resolve to a different CF account; the cached usage
	// reading belongs to the old credential (audit 6-1). Re-saving the same
	// token must not invalidate it: a refresh failure after the cache was
	// cleared would publish as a quota recovery (audit F06).
	if !sameToken {
		if err := h.db.WithContext(c).Where("key = ?", cfquota.CacheKey(id)).Delete(&model.Config{}).Error; err != nil {
			// Leaving the new token beside the old cache would bind that
			// reading to the wrong credential. Restore the prior state so a
			// retry is still recognized as a token change (R14/A1-2).
			log.Error().Err(err).Str("account", id.String()).Msg("cf: drop usage cache after token change failed")
			var rollbackErr error
			if readErr == nil {
				rollbackErr = writeTokenFile(id, string(existing))
			} else {
				rollbackErr = os.Remove(cfTokenPath(id))
				if errors.Is(rollbackErr, os.ErrNotExist) {
					rollbackErr = nil
				}
			}
			if rollbackErr != nil {
				// Double fault: do not claim a rollback that did not
				// happen; the stored credential is unconfirmed (R1).
				log.Error().Err(rollbackErr).Str("account", id.String()).Msg("cf: roll back token file after cache cleanup failure failed")
				response.InternalError(c, "令牌状态未确认 (token state unconfirmed): usage cache cleanup and token rollback both failed, check storage and reconfigure")
				return
			}
			response.InternalError(c, "usage cache cleanup failed; token change rolled back, please retry")
			return
		}
	}
	// 记录 has_token 标记（不写 token 本体）。列级 SQL 一次算好：读 acc.Note 再
	// 整串写回会覆盖并发写入的 note（P1-F）。
	if err := h.db.WithContext(c).Model(&model.CFAccount{}).Where("id = ?", id).
		Update("note", gorm.Expr(cfTokenNoteSQL(h.db.Dialector.Name()))).Error; err != nil {
		// The token is stored but has_token would keep reporting the old
		// state; say so instead of a clean success. Re-saving the same
		// token retries only this marker (sameToken skips cache cleanup).
		log.Error().Err(err).Str("account", id.String()).Msg("cf: token stored but note marker update failed")
		response.InternalError(c, "token stored but has_token marker update failed, please retry")
		return
	}
	response.OK(c, gin.H{"account_id": id.String(), "has_token": true})
}

// COALESCE prevents a NULL note from dropping the marker (RA-13).
func cfTokenNoteSQL(dialect string) string {
	if dialect == "sqlite" {
		// Use a literal '=' in place of the PostgreSQL chr(61) obfuscation.
		return `CASE WHEN instr(COALESCE(note, ''), 'has_token=') > 0 THEN note
			      WHEN COALESCE(note, '') = '' THEN 'has_token=true'
			      ELSE note || ' | has_token=true' END`
	}
	return `CASE WHEN strpos(COALESCE(note, ''), 'has_' || 'token' || chr(61)) > 0 THEN note
		      WHEN COALESCE(note, '') = '' THEN 'has_' || 'token' || chr(61) || 'true'
		      ELSE note || ' | has_' || 'token' || chr(61) || 'true' END`
}

// TokenStatus handles GET /api/v1/cf/accounts/{id}/token.
func (h *CFHandler) TokenStatus(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.BadRequest(c, "invalid id")
		return
	}
	if err := h.db.WithContext(c.Request.Context()).
		Select("id").First(&model.CFAccount{}, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "account not found")
		} else {
			response.InternalError(c, "failed to read account")
		}
		return
	}
	_, statErr := os.Stat(cfTokenPath(id))
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		// An unreadable token store is not "no token configured": reporting
		// has_token=false would send the operator to re-enter a credential
		// that may be fine (audit 6-5).
		log.Error().Err(statErr).Str("account", id.String()).Msg("cf: stat token file failed")
		response.InternalError(c, "failed to read token state")
		return
	}
	response.OK(c, gin.H{"account_id": id.String(), "has_token": statErr == nil})
}

type selfCheckResult struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	IP      string `json:"ip,omitempty"`
	Loc     string `json:"loc,omitempty"`
	Colo    string `json:"colo,omitempty"`
	Latency int    `json:"latency_ms"`
	Detail  string `json:"detail,omitempty"`
}

// applySelfCheckResponse folds one trace response into res. A body that
// fails mid-read (timeout or reset after a 200 head) is a failed probe,
// not an ok one with empty fields: this endpoint exists to diagnose
// exactly that class of breakage (R12/A-8).
func applySelfCheckResponse(res selfCheckResult, resp *http.Response) selfCheckResult {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		res.OK = false
		res.Detail = "read response body: " + err.Error()
		return res
	}
	res.OK = resp.StatusCode == http.StatusOK
	// cloudflare trace format: ip=..&loc=..&colo=..
	for _, kv := range strings.Split(string(body), "\n") {
		parts := strings.SplitN(strings.TrimSpace(kv), "=", 2)
		if len(parts) == 2 {
			switch parts[0] {
			case "ip":
				res.IP = parts[1]
			case "loc":
				res.Loc = parts[1]
			case "colo":
				res.Colo = parts[1]
			}
		}
	}
	if res.IP == "" && res.OK {
		trimmed := strings.TrimSpace(string(body))
		res.Detail = trimmed[:min(60, len(trimmed))]
	}
	return res
}

// SelfCheck handles POST /api/v1/cf/selfcheck.
// Performs a 4-way egress self-test from the NAS host, mirroring the
// edgetunnel panel pattern: direct-CN, direct-CF(landing), proxied, wall test.
func (h *CFHandler) SelfCheck(c *gin.Context) {
	// The "direct" probe must not inherit HTTPS_PROXY from the environment:
	// the default transport honours it, which made direct and proxied rows
	// measure the same path (audit 6-9).
	// One-shot transport, like the proxied probe below: close its idle
	// connections when the check ends instead of leaving them to the
	// 30s idle timeout on every call (R10).
	directTransport := &http.Transport{Proxy: nil, IdleConnTimeout: 30 * time.Second}
	defer directTransport.CloseIdleConnections()
	client := &http.Client{Timeout: 8 * time.Second, Transport: directTransport}
	do := func(name, url string, useProxy bool) selfCheckResult {
		res := selfCheckResult{Name: name}
		req, err := http.NewRequestWithContext(c.Request.Context(), "GET", url, nil)
		if err != nil {
			// A nil request would panic inside the client below.
			return selfCheckResult{Name: name, Detail: err.Error()}
		}
		start := time.Now()
		var resp *http.Response
		if useProxy {
			// The Docker bridge address and the mixed port of the local mihomo;
			// a deployment that runs either elsewhere sets CF_SELFCHECK_PROXY.
			proxyURL, perr := neturl.Parse(selfCheckProxy())
			if perr == nil {
				// One-shot transport: close its idle connections when the
				// probe ends instead of accumulating pools per call
				// (audit 6-8).
				tr := &http.Transport{Proxy: http.ProxyURL(proxyURL), IdleConnTimeout: 30 * time.Second}
				defer tr.CloseIdleConnections()
				resp, err = (&http.Client{Timeout: 8 * time.Second, Transport: tr}).Do(req)
			} else {
				err = perr
			}
		} else {
			resp, err = client.Do(req)
		}
		res.Latency = int(time.Since(start).Milliseconds())
		if err != nil {
			res.Detail = err.Error()
			return res
		}
		return applySelfCheckResponse(res, resp)
	}
	// Each probe owns its channel slot and always publishes a result, so a panic
	// inside one of them (recorded by safe.Go) cannot leave this handler waiting
	// on a value that never arrives.
	probe := func(ch chan selfCheckResult, name, target string, useProxy bool) {
		safe.Go("cf-selfcheck-"+name, func() {
			res := selfCheckResult{Name: name, Detail: "probe aborted"}
			defer func() { ch <- res }()
			res = do(name, target, useProxy)
		})
	}
	r1 := make(chan selfCheckResult, 1)
	r2 := make(chan selfCheckResult, 1)
	// Two probes, not three: the former "direct_cn" row requested the same URL
	// over the same non-proxied path as "direct_cf", so the two rows could only
	// ever agree — it looked like an independent measurement and was not one.
	probe(r1, "direct_cf", "https://www.cloudflare.com/cdn-cgi/trace", false)
	probe(r2, "proxied", "https://www.cloudflare.com/cdn-cgi/trace", true)
	results := []selfCheckResult{<-r1, <-r2}
	response.OK(c, gin.H{"results": results, "checked_at": time.Now()})
}

// AccountUsage handles GET /api/v1/cf/accounts/{id}/usage.
// Reads the account's Analytics token file, resolves its CF accountTag,
// queries workersInvocationsAdaptive for today (UTC) totals and hourly
// distribution. Cached for 5 minutes to avoid hammering the CF API.
// usageHour is one hour of request counts from a Cloudflare usage dataset.
type usageHour struct {
	Hour     string
	Requests int64
}

// mergeHourlyRequests sums the Workers and Pages Functions request counts per
// hour.
//
// Both datasets must be read: a Pages-only deployment reports every request
// through pagesFunctionsInvocationsAdaptiveGroups while
// workersInvocationsAdaptive stays empty, so querying just one under-reported
// the fleet — measured 2026-12-05, an account serving a subscription through
// Pages showed 0 of its 100k daily requests.
//
// Keying by hour rather than summing totals keeps the UI chart correct when the
// two datasets cover overlapping but different hour buckets.
func mergeHourlyRequests(workers, pages []usageHour) map[string]int64 {
	perHour := make(map[string]int64, len(workers)+len(pages))
	for _, u := range workers {
		perHour[u.Hour] += u.Requests
	}
	for _, u := range pages {
		perHour[u.Hour] += u.Requests
	}
	return perHour
}

func (h *CFHandler) AccountUsage(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.BadRequest(c, "invalid id")
		return
	}
	payload, err := h.accountUsage(c.Request.Context(), id, false)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.NotFound(c, "account not found")
			return
		}
		if errors.Is(err, errNoToken) {
			response.NotFound(c, "token not configured for this account")
			return
		}
		if payload == nil {
			log.Error().Err(err).Str("account", id.String()).Msg("cf: account usage failed")
			response.InternalError(c, "failed to read account usage")
			return
		}
		// Fresh reading, failed cache write: serve the reading, keep the
		// failure visible in the log (audit 6-6).
		log.Warn().Err(err).Str("account", id.String()).Msg("cf: account usage not cached")
	}
	response.OK(c, payload)
}

// errNoToken reports a missing token file so callers can answer 404 while the
// background refresher can skip the account quietly.
var errNoToken = errors.New("token not configured for this account")

// accountUsage resolves one account's daily Workers quota. It returns a cached
// value only when force is false, the entry is less than five minutes old, its
// date is today, and its account_tag matches the account's binding. Unbound
// accounts never use the cache. force=true skips the cache return, performs a
// live query, and updates the cache; the periodic refresher uses it so a stale
// quota does not silently disable the account filter while nobody has the UI
// open.
func (h *CFHandler) accountUsage(ctx context.Context, id uuid.UUID, force bool) (map[string]any, error) {
	var acc model.CFAccount
	if err := h.db.WithContext(ctx).Select("account_tag").First(&acc, "id = ?", id).Error; err != nil {
		return nil, fmt.Errorf("read account: %w", err)
	}
	tb, err := os.ReadFile(cfTokenPath(id))
	if err != nil {
		// Only a missing file means "not configured". A permission or I/O
		// failure reported as errNoToken was skipped silently by the
		// refresher forever (audit 6-5).
		if errors.Is(err, os.ErrNotExist) {
			return nil, errNoToken
		}
		return nil, fmt.Errorf("read token file: %w", err)
	}
	token := strings.TrimSpace(string(tb))
	tokenSum := sha256.Sum256(tb)
	tokenHash := hex.EncodeToString(tokenSum[:])
	// 5-min cache in configs table
	var cached string
	cacheKey := cfquota.CacheKey(id)
	// A cache read failure is a cache miss, not a wrong answer: fall through and
	// fetch. Reported because a failing read here also means the 10s path is
	// hitting the database on every subscription request.
	if err := h.db.WithContext(ctx).Raw("SELECT value FROM configs WHERE key = ?", cacheKey).Scan(&cached).Error; err != nil {
		log.Warn().Err(err).Str("account", id.String()).Msg("cf: usage cache read failed")
	}
	if cached != "" {
		var entry struct {
			FetchedAt time.Time       `json:"fetched_at"`
			UsageDate string          `json:"usage_date"`
			Payload   json.RawMessage `json:"payload"`
			TokenHash string          `json:"token_hash"`
		}
		// A cached entry we cannot decode is not a usable reading: fall through and
		// refetch instead of handing back a nil payload. The entry must also
		// describe TODAY: a reading fetched at 23:59 UTC is yesterday's
		// total_today one minute later (audit 6-7).
		// A missing token_hash predates credential binding and must miss;
		// a fetched_at in the future would make time.Since negative and look
		// fresh, so reject entries beyond now+5m (R14/A1-2, R14/A1-3).
		if !force && json.Unmarshal([]byte(cached), &entry) == nil &&
			entry.TokenHash == tokenHash &&
			time.Since(entry.FetchedAt) < 5*time.Minute &&
			!entry.FetchedAt.After(time.Now().Add(5*time.Minute)) &&
			usageEntryDate(entry.UsageDate, entry.FetchedAt) == time.Now().UTC().Format("2006-01-02") {
			var payload map[string]any
			if json.Unmarshal(entry.Payload, &payload) == nil && payload != nil {
				// A legacy entry billed to a different CF account must not
				// survive the binding (audit 6-1).
				if acc.AccountTag != "" {
					if tag, _ := payload["account_tag"].(string); tag == acc.AccountTag {
						return payload, nil
					}
				}
			}
		}
	}
	client := &http.Client{Timeout: 20 * time.Second}
	// 1) resolve accountTag
	req, _ := http.NewRequestWithContext(ctx, "GET", cfAPIBaseURL+"/client/v4/accounts", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call CF accounts API: %w", err)
	}
	defer resp.Body.Close()
	var accts struct {
		Result []struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	// Both decodes here used to ignore their errors. A failed parse left the
	// struct zeroed, which downstream became total_today = 0, which was cached
	// and then read by cfquota.Exhausted as "this account is fine" — putting a
	// fleet that has actually spent its quota back into the subscription, where
	// every entry answers 429. An unreadable reading is not evidence of zero
	// usage, so it has to be an error.
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cf accounts API returned %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&accts); err != nil {
		resp.Body.Close()
		return nil, fmt.Errorf("decode CF accounts: %w", err)
	}
	resp.Body.Close()
	visibleIDs := make([]string, 0, len(accts.Result))
	for _, a := range accts.Result {
		visibleIDs = append(visibleIDs, a.ID)
	}
	atag, err := h.resolveAccountTag(ctx, id, acc.AccountTag, visibleIDs, sha256.Sum256(tb))
	if err != nil {
		return nil, err
	}
	var current model.CFAccount
	if err := h.db.WithContext(ctx).Select("account_tag").First(&current, "id = ?", id).Error; err != nil {
		return nil, fmt.Errorf("recheck account binding: %w", err)
	}
	currentToken, err := os.ReadFile(cfTokenPath(id))
	if err != nil {
		return nil, fmt.Errorf("recheck token file: %w", err)
	}
	if current.AccountTag != atag || sha256.Sum256(currentToken) != sha256.Sum256(tb) {
		return nil, errors.New("account binding or token changed during usage lookup")
	}
	// 2) GraphQL: today totals + hourly. One time base for the query window
	// and the cache stamp, so a request straddling UTC midnight cannot label
	// yesterday's totals as today's (audit 6-7).
	queryStart := time.Now().UTC()
	todayUTC := queryStart.Format("2006-01-02T00:00:00Z")
	tomorrowUTC := queryStart.Truncate(24 * time.Hour).Add(24 * time.Hour).Format("2006-01-02T00:00:00Z")
	// Variables, not string interpolation: accountTag comes back from the CF API and
	// must never be able to change the shape of the query text.
	//
	// Two datasets, because a fleet can be served by either runtime and they are
	// counted separately. A Pages project's Functions do NOT appear in
	// workersInvocationsAdaptive: measured 2026-12-05, the dcf1 Pages project was
	// serving 7,260 requests that day while the Workers query returned zero, so
	// the quota read as 0/100000 for an account that was plainly busy. Reading
	// only one dataset under-reports the fleet and, in the other direction, an
	// account near its limit could look idle.
	const gqlQuery = `query($tag: String!, $from: Time!, $to: Time!) {
	  viewer {
	    accounts(filter: {accountTag: $tag}) {
	      workersInvocationsAdaptive(limit: 48, filter: {datetime_geq: $from, datetime_lt: $to}) {
	        dimensions { datetimeHour }
	        sum { requests }
	      }
	      pagesFunctionsInvocationsAdaptiveGroups(limit: 48, filter: {datetime_geq: $from, datetime_lt: $to}) {
	        dimensions { datetimeHour }
	        sum { requests }
	      }
	    }
	  }
	}`
	gqlBody, err := json.Marshal(map[string]any{
		"query":     gqlQuery,
		"variables": map[string]any{"tag": atag, "from": todayUTC, "to": tomorrowUTC},
	})
	if err != nil {
		return nil, fmt.Errorf("encode CF GraphQL request: %w", err)
	}
	gqlReq, _ := http.NewRequestWithContext(ctx, "POST",
		cfAPIBaseURL+"/client/v4/graphql", bytes.NewReader(gqlBody))
	gqlReq.Header.Set("Authorization", "Bearer "+token)
	gqlReq.Header.Set("Content-Type", "application/json")
	gresp, err := client.Do(gqlReq)
	if err != nil {
		return nil, fmt.Errorf("call CF GraphQL: %w", err)
	}
	defer gresp.Body.Close()
	if gresp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CF GraphQL returned %d", gresp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(gresp.Body, 16384))
	if err != nil {
		return nil, fmt.Errorf("read CF GraphQL response: %w", err)
	}

	var gresp2 struct {
		Data struct {
			Viewer struct {
				Accounts []struct {
					WorkersInvocationsAdaptive []struct {
						Dimensions struct {
							DatetimeHour string `json:"datetimeHour"`
						} `json:"dimensions"`
						Sum struct {
							Requests int64 `json:"requests"`
						} `json:"sum"`
					} `json:"workersInvocationsAdaptive"`
					PagesFunctionsInvocationsAdaptiveGroups []struct {
						Dimensions struct {
							DatetimeHour string `json:"datetimeHour"`
						} `json:"dimensions"`
						Sum struct {
							Requests int64 `json:"requests"`
						} `json:"sum"`
					} `json:"pagesFunctionsInvocationsAdaptiveGroups"`
				} `json:"accounts"`
			} `json:"viewer"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &gresp2); err != nil {
		return nil, fmt.Errorf("decode CF GraphQL: %w", err)
	}
	// GraphQL reports failures as a top-level "errors" array with HTTP 200, so a
	// status check alone is not enough.
	if len(gresp2.Errors) > 0 {
		return nil, fmt.Errorf("CF GraphQL error: %s", gresp2.Errors[0].Message)
	}
	// An account that simply used nothing today still comes back as one entry
	// with an empty hour list — that is a real zero. No account entry at all
	// means the query did not answer, which must not be cached as zero usage.
	if len(gresp2.Data.Viewer.Accounts) == 0 {
		return nil, errors.New("CF GraphQL returned no account data")
	}
	// Merge the two datasets per hour: the fleet can mix Workers and Pages, and a
	// single day's quota is the sum of what both runtimes served.
	acct := gresp2.Data.Viewer.Accounts[0]
	// Both datasets absent/null (nil slices) means the query did not
	// actually answer for this account; empty arrays are a real zero.
	// Caching the nil case as zero usage would mark a busy account
	// unexhausted (audit 6-7).
	if acct.WorkersInvocationsAdaptive == nil && acct.PagesFunctionsInvocationsAdaptiveGroups == nil {
		return nil, errors.New("CF GraphQL returned no usage datasets")
	}
	workers := make([]usageHour, 0, len(acct.WorkersInvocationsAdaptive))
	for _, u := range acct.WorkersInvocationsAdaptive {
		workers = append(workers, usageHour{Hour: u.Dimensions.DatetimeHour, Requests: u.Sum.Requests})
	}
	pages := make([]usageHour, 0, len(acct.PagesFunctionsInvocationsAdaptiveGroups))
	for _, u := range acct.PagesFunctionsInvocationsAdaptiveGroups {
		pages = append(pages, usageHour{Hour: u.Dimensions.DatetimeHour, Requests: u.Sum.Requests})
	}
	perHour := mergeHourlyRequests(workers, pages)
	hours := make([]string, 0, len(perHour))
	for h := range perHour {
		hours = append(hours, h)
	}
	sort.Strings(hours)
	hourly := make([]gin.H, 0, len(hours))
	total := int64(0)
	for _, h := range hours {
		hourly = append(hourly, gin.H{"hour": h, "requests": perHour[h]})
		total += perHour[h]
	}
	payload := gin.H{
		"total_today": total,
		"quota_daily": cfQuotaDaily,
		// 0-100, not a 0-1 fraction: divided by the quota and multiplied by 100.
		// The old total/1000/100 divided by the quota only, so a full 100k day
		// reported 1% instead of 100%.
		"percent":     float64(total) * 100 / cfQuotaDaily,
		"hourly":      hourly,
		"account_tag": atag,
	}
	// Do not write a reading if the binding or credential changed while it
	// was being fetched. The fresh result is still returned to this caller.
	// Every failure here leaves the previous cache entry in place, so all
	// three carry errUsageCacheWrite: the background refresher must skip
	// publishing the stale reading exactly as it does when the cache
	// write itself fails (R10, R12/A-9).
	tokenFileMu.Lock()
	defer tokenFileMu.Unlock()
	var latest model.CFAccount
	if err := h.db.WithContext(ctx).Select("account_tag").First(&latest, "id = ?", id).Error; err != nil {
		return payload, fmt.Errorf("%w: recheck account before cache write: %w", errUsageCacheWrite, err)
	}
	latestToken, err := os.ReadFile(cfTokenPath(id))
	if err != nil {
		return payload, fmt.Errorf("%w: recheck token before cache write: %w", errUsageCacheWrite, err)
	}
	if latest.AccountTag != current.AccountTag || sha256.Sum256(latestToken) != sha256.Sum256(currentToken) {
		return nil, fmt.Errorf("%w: account binding or token changed during usage lookup", errUsageCacheWrite)
	}
	// cache
	fetchedAt := queryStart.UTC().Format(time.RFC3339Nano)
	cb, _ := json.Marshal(map[string]any{
		"fetched_at": fetchedAt,
		"usage_date": queryStart.Format("2006-01-02"),
		"payload":    payload,
		"token_hash": tokenHash,
	})
	upsert := "INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) " +
		"ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at"
	// R15/A-1: a cached fetched_at beyond the read side's now+5m skew bound is
	// rejected as a miss, so the monotonic guard must not also block the fresh
	// reading from overwriting it — otherwise the entry never self-heals and
	// the exhausted set never publishes for that account.
	switch h.db.Dialector.Name() {
	case "sqlite":
		upsert += " WHERE CASE WHEN json_valid(configs.value) " +
			"AND json_type(configs.value, '$.fetched_at') = 'text' " +
			"THEN COALESCE(julianday(json_extract(configs.value, '$.fetched_at')) <= " +
			"julianday(json_extract(EXCLUDED.value, '$.fetched_at')) OR " +
			"julianday(json_extract(configs.value, '$.fetched_at')) > julianday(?), 1) ELSE 1 END"
	case "postgres":
		upsert += " WHERE CASE WHEN pg_input_is_valid(configs.value, 'jsonb') THEN " +
			"CASE WHEN pg_input_is_valid(configs.value::jsonb ->> 'fetched_at', 'timestamptz') " +
			"THEN (configs.value::jsonb ->> 'fetched_at')::timestamptz <= " +
			"(EXCLUDED.value::jsonb ->> 'fetched_at')::timestamptz OR " +
			"(configs.value::jsonb ->> 'fetched_at')::timestamptz > ? ELSE TRUE END ELSE TRUE END"
	}
	now := time.Now()
	if err := h.db.WithContext(ctx).Exec(
		upsert, cacheKey, string(cb), now, now.UTC().Add(5*time.Minute)).Error; err != nil {
		// The reading is real but unpersisted: return it WITH the failure
		// so the background refresher logs it instead of publishing from a
		// stale snapshot as if the refresh had landed (audit 6-6). The
		// foreground handler still serves the fresh payload.
		return payload, fmt.Errorf("%w: %v", errUsageCacheWrite, err)
	}
	return payload, nil
}

// errUsageCacheWrite marks a successful fetch whose cache write failed.
var errUsageCacheWrite = errors.New("usage cache write failed")

// usageEntryDate resolves a cache entry's usage day, falling back to the
// fetch timestamp's UTC date for entries written before usage_date existed.
func usageEntryDate(usageDate string, fetchedAt time.Time) string {
	if usageDate != "" {
		return usageDate
	}
	return fetchedAt.UTC().Format("2006-01-02")
}

// StartUsageRefresher keeps each account's quota reading warm.
//
// The usage figures are what let distribution drop an account whose Workers
// quota is spent, and that decision is only as good as the reading behind it.
// Serving the reading purely on demand meant it aged whenever nobody had the UI
// open: a stale figure silently disabled the filter. This loop refreshes on a
// fixed interval instead, so the answer is never older than one interval.
//
// The interval only has to beat the pool's own cadence - nodes change state on
// the checker cycle, every two hours - so anything well under that is enough.
// RebuildTrigger lets the refresher refresh the distribution cache, which is
// what makes a restored fleet visible without waiting for the next node change.
type RebuildTrigger interface{ TriggerRebuild(context.Context) }

// releaseRecoveredNodes marks a just-recovered account's recently-working
// nodes alive again. Only nodes with a successful probe inside the last
// week are restored: a quota outage lasts at most a day, so a node with no
// success in seven days was broken for its own reasons and must earn its
// way back through the retest round, not ride the account's recovery into
// the subscription unverified (audit 6-2).
func releaseRecoveredNodes(ctx context.Context, db *gorm.DB, ids []uuid.UUID) error {
	// F1-4: bind the cutoff and timestamps from Go and expand the account
	// list as IN chunks. The previous ANY(?::uuid[]) / now() / interval
	// form is PostgreSQL-only, and this update runs inside the quota
	// publication transaction — on SQLite it rolled back the whole
	// publication, not just the restore.
	now := time.Now().UTC()
	cutoff := now.Add(-7 * 24 * time.Hour)
	for start := 0; start < len(ids); start += 5000 {
		end := start + 5000
		if end > len(ids) {
			end = len(ids)
		}
		// Pre-lock only the candidate rows in id order (reaudit5
		// concurrency L4, cross-review M5): the UPDATE below otherwise
		// locks in scan order inside a transaction already holding
		// advisory locks, which can invert against id-ordered writers
		// and deadlock the publication. Locking every account node held
		// rows the UPDATE never touches (no recent success) behind the
		// publication; the candidate predicate mirrors the UPDATE's, and
		// NO KEY UPDATE (only alive/updated_at change) lets FK child
		// inserts proceed meanwhile.
		if db.Dialector.Name() == "postgres" {
			var locked []uuid.UUID
			if err := db.WithContext(ctx).Raw(
				"SELECT id FROM nodes WHERE cf_account_id IN ? AND archived_at IS NULL"+
					" AND id IN (SELECT node_id FROM node_initial_checks"+
					"   WHERE latency_ms >= 0 AND checked_at > ?)"+
					" ORDER BY id FOR NO KEY UPDATE",
				ids[start:end], cutoff).Scan(&locked).Error; err != nil {
				return err
			}
		}
		if err := db.WithContext(ctx).Exec(
			"UPDATE nodes SET alive = true, updated_at = ?"+
				" WHERE cf_account_id IN ? AND archived_at IS NULL"+
				" AND id IN (SELECT node_id FROM node_initial_checks"+
				"   WHERE latency_ms >= 0 AND checked_at > ?)",
			now, ids[start:end], cutoff).Error; err != nil {
			return err
		}
	}
	return nil
}

// publishUsageQuota commits publication, optimistic recovery and retest together.
// Astra-03: a failed step must leave the raw previous set available for retry.
//
// The optimistic restore puts a recovered fleet back before the retest
// measures it: an ended outage is positive evidence about the account, and
// the nodes behind it were working when the outage began, so waiting for a
// round to re-prove it would keep a working fleet out of the subscription
// for up to a cycle after the quota already came back. Restoring them and
// letting the next round refute is the cheaper mistake: a broken node shows
// up for one round, whereas a held-back fleet is invisible for hours. The
// restore stays bounded to nodes with a successful probe in the last week
// (releaseRecoveredNodes): longer-dead nodes were not the outage's doing.
func publishUsageQuota(ctx context.Context, db *gorm.DB, rebuild RebuildTrigger) error {
	var published cfquota.PublishResult
	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		published, err = cfquota.PublishExhausted(tx)
		if err != nil {
			return err
		}
		// Astra-03: restore only after retest has been queued in this transaction.
		// Neither the optimistic restore nor its verification may commit alone.
		return releaseRecoveredNodes(ctx, tx, published.Released)
	}); err != nil {
		return err
	}
	// A-35: both removal from and admission to distribution change its cache.
	if len(published.Released) > 0 || len(published.Added) > 0 {
		if rebuild != nil {
			rebuild.TriggerRebuild(ctx)
		}
		if len(published.Released) > 0 {
			log.Info().Int("accounts", len(published.Released)).
				Msg("cf: quota recovered, fleet restored and queued for retest")
		}
	}
	return nil
}

// usageRefreshTick cleans up token staging on every refresh so leftovers do not
// require a restart to be discarded. Keep the startup cleanup as well.
func usageRefreshTick(ctx context.Context, db *gorm.DB, rebuild RebuildTrigger) {
	if err := CleanupTokenStaging(ctx, db); err != nil {
		log.Warn().Err(err).Msg("cf: token staging cleanup failed")
	}

	h := &CFHandler{db: db}
	var ids []uuid.UUID
	if err := db.WithContext(ctx).
		Raw("SELECT id FROM cf_accounts WHERE enabled = true").Scan(&ids).Error; err != nil {
		log.Warn().Err(err).Msg("cf: usage refresh skipped")
		return
	}
	cacheWriteFailed := false
	for _, id := range ids {
		if _, err := h.accountUsage(ctx, id, true); err != nil {
			// A missing token is expected for accounts nobody configured;
			// anything else is worth a line so a silent quota filter does
			// not go unnoticed.
			if !errors.Is(err, errNoToken) {
				log.Warn().Err(err).Str("account", id.String()).Msg("cf: usage refresh failed")
			}
			if errors.Is(err, errUsageCacheWrite) {
				cacheWriteFailed = true
			}
		}
	}
	if cacheWriteFailed {
		// A fresh reading that could not be cached leaves the previous
		// cache entry in place; publishing now would republish that
		// stale reading as if the refresh had landed (R10). Keep the
		// last published set and let the next tick retry.
		log.Warn().Msg("cf: usage cache write failed; skipping quota publish")
		return
	}
	// Publish once, after every reading is refreshed, so SQL readers see a
	// consistent list rather than a half-updated fleet. Publishing a plain
	// list is also what keeps the usage JSON out of the queries.
	if err := publishUsageQuota(ctx, db, rebuild); err != nil {
		log.Warn().Err(err).Msg("cf: publish exhausted set failed")
		return
	}
}

func StartUsageRefresher(ctx context.Context, db *gorm.DB, interval time.Duration, rebuild RebuildTrigger) {
	safe.GoLoop(ctx, "cf-usage-refresher", func() {
		usageRefreshTick(ctx, db, rebuild)
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				usageRefreshTick(ctx, db, rebuild)
			}
		}
	})
}
