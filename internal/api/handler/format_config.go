package handler

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var errFormatConfigConflict = errors.New("format config changed since it was read")

// FormatConfigHandler handles GET/PUT /api/v1/format-configs.
type FormatConfigHandler struct {
	db *gorm.DB
}

// List returns the current config for every registered format.
func (h *FormatConfigHandler) List(c *gin.Context) {
	factories := format.All()

	// One read for every saved config instead of one query per format.
	var rows []model.FormatConfig
	if err := h.db.WithContext(c.Request.Context()).Find(&rows).Error; err != nil {
		formatReadError(c, err)
		return
	}
	byName := make(map[string]model.FormatConfig, len(rows))
	for _, row := range rows {
		byName[row.FormatName] = row
	}

	entries := make([]api.FormatConfigEntry, 0, len(factories))
	for _, f := range factories {
		entry, err := entryFromRow(f.Name(), f, byName)
		if err != nil {
			formatReadError(c, err)
			return
		}
		entries = append(entries, entry)
	}

	c.JSON(http.StatusOK, entries)
}

// entryFromRow renders one format entry from a preloaded row set; a
// missing row falls back to the factory template.
func entryFromRow(name string, factory format.FormatFactory, byName map[string]model.FormatConfig) (api.FormatConfigEntry, error) {
	entry := api.FormatConfigEntry{FormatName: name}
	var data []byte
	if row, ok := byName[name]; ok {
		data = []byte(row.Config)
		entry.UpdatedAt = &row.UpdatedAt
	} else {
		data = factory.DefaultConfig()
	}
	if err := json.Unmarshal(data, &entry.Config); err != nil || entry.Config == nil {
		return entry, fmt.Errorf("invalid configuration for %s", name)
	}
	return entry, nil
}

// Get returns the config for a single format.
func (h *FormatConfigHandler) Get(c *gin.Context, formatName string) {
	factory, ok := format.Get(formatName)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "unknown format: " + formatName})
		return
	}
	entry, etag, err := h.toEntry(c, formatName, factory)
	if err != nil {
		formatReadError(c, err)
		return
	}
	c.Header("ETag", etag)
	c.JSON(http.StatusOK, entry)
}

// formatConfigETagValue fingerprints one config document for If-Match
// optimistic concurrency.
func formatConfigETagValue(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// Update persists a new config JSON for one format.
func (h *FormatConfigHandler) Update(c *gin.Context, formatName string) {
	factory, ok := format.Get(formatName)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "unknown format: " + formatName})
		return
	}

	var req api.FormatConfigUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.Config == nil {
		log.Warn().Err(err).Str("format", formatName).Msg("format-config: invalid request body")
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	raw, err := json.Marshal(req.Config)
	if err != nil {
		log.Error().Err(err).Str("format", formatName).Msg("format-config: encode failed")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to encode format config"})
		return
	}

	// Trial-generate before persisting: JSON validity alone let a config
	// that breaks generation save cleanly and fail every subscription
	// request afterwards (verify V-FormatConfig).
	if err := trialGenerate(factory, raw); err != nil {
		log.Warn().Err(err).Str("format", formatName).Msg("format-config: trial generation failed")
		c.JSON(http.StatusBadRequest, gin.H{"error": "config fails trial generation: " + err.Error()})
		return
	}

	expected := c.GetHeader("If-Match")
	row := model.FormatConfig{
		FormatName: formatName,
		Config:     string(raw),
		UpdatedAt:  time.Now(),
	}
	err = h.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		return saveFormatConfig(tx, &row, factory, expected)
	})
	if errors.Is(err, errFormatConfigConflict) {
		c.JSON(http.StatusConflict, gin.H{"error": "format config changed; reload before saving"})
		return
	}
	if err != nil {
		log.Error().Err(err).Str("format", formatName).Msg("format-config: save failed")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save format config"})
		return
	}

	c.Header("ETag", formatConfigETagValue(raw))
	c.JSON(http.StatusOK, api.FormatConfigEntry{FormatName: formatName, Config: req.Config, UpdatedAt: &row.UpdatedAt})
}

// saveFormatConfig checks the editor's read version in the same transaction
// as its write. Clients without If-Match retain last-write-wins behavior.
func saveFormatConfig(tx *gorm.DB, row *model.FormatConfig, factory format.FormatFactory, expected string) error {
	if expected == "" {
		return tx.Save(row).Error
	}
	q := tx
	if tx.Dialector.Name() == "postgres" {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var current model.FormatConfig
	err := q.First(&current, "format_name = ?", row.FormatName).Error
	missing := errors.Is(err, gorm.ErrRecordNotFound)
	if err != nil && !missing {
		return err
	}
	data := []byte(current.Config)
	if missing {
		data = factory.DefaultConfig()
	}
	if expected != formatConfigETagValue(data) {
		return errFormatConfigConflict
	}
	if !missing {
		return tx.Save(row).Error
	}

	// An absent row cannot be locked. Save would first UPDATE a row that
	// appeared after our read, then upsert on a miss. Only an insert is safe.
	result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(row)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errFormatConfigConflict
	}
	return nil
}

// newTrialNode fills only the fields required by the offline formatters.
// These values live for one validation and never belong to a saved config.
func newTrialNode(raw map[string]any) (*node.ProxyNode, error) {
	switch raw["type"] {
	case "trojan", "ss":
		raw["password"] = rand.Text()
	case "masque":
		raw["private-key"] = rand.Text()
		raw["public-key"] = rand.Text()
	}
	return node.New(raw)
}

// trialGenerate runs one generation with synthetic nodes under the
// candidate config, so a config that parses as JSON but breaks the format's
// template or option handling is rejected at save time. The fixture spans
// several regions and protocols and exercises the region-grouping surface
// (PushWithRegion/PushSmart/region-main) that a single vless node never
// touches: template errors that only fire with multiple groups used to
// save cleanly and fail at subscription time (reaudit5 L6).
func trialGenerate(factory format.FormatFactory, raw []byte) error {
	gen := factory.NewGenerator()
	if rg, ok := gen.(interface{ EnableRegionMainSelection() }); ok {
		rg.EnableRegionMainSelection()
	}
	fixtures := []struct {
		name   string
		region string
		raw    map[string]any
	}{
		{"trial-hk-1", "HK", map[string]any{
			"name": "trial-hk-1", "type": "vless", "server": "hk.example.com",
			"port": 443, "uuid": "00000000-0000-0000-0000-000000000000",
			"tls": true, "network": "ws", "servername": "hk.example.com",
			"ws-opts": map[string]any{"path": "/"},
		}},
		{"trial-hk-2", "HK", map[string]any{
			"name": "trial-hk-2", "type": "trojan", "server": "hk2.example.com",
			"port": 443, "sni": "hk2.example.com",
		}},
		{"trial-jp-1", "JP", map[string]any{
			"name": "trial-jp-1", "type": "ss", "server": "jp.example.com",
			"port": 8388, "cipher": "aes-256-gcm",
		}},
		{"trial-us-1", "US", map[string]any{
			"name": "trial-us-1", "type": "vmess", "server": "us.example.com",
			"port": 443, "uuid": "00000000-0000-0000-0000-000000000000",
			"alterId": 0, "cipher": "auto", "tls": true, "network": "ws",
			"servername": "us.example.com", "ws-opts": map[string]any{"path": "/"},
		}},
	}
	for _, f := range fixtures {
		n, err := newTrialNode(f.raw)
		if err != nil {
			continue
		}
		if rg, ok := gen.(interface {
			PushWithRegion(n *node.ProxyNode, name, region string)
		}); ok {
			rg.PushWithRegion(n, f.name, f.region)
		} else {
			gen.Push(n, f.name)
		}
		if sg, ok := gen.(interface{ PushSmart(region, name string) }); ok {
			sg.PushSmart(f.region, f.name)
		}
	}
	// Feature surfaces beyond plain pushes (reaudit5 cross-review L8):
	// a template/config that only breaks when fallback groups, chain
	// dialer-proxy entries or a MASQUE/WARP leaf are present used to
	// save cleanly and fail at subscription time. Exercise each surface
	// the generator exposes, mirroring how distribution drives it.
	if fb, ok := gen.(interface {
		PushFallback(n *node.ProxyNode, name string, servers []string) []string
		AddRegionMember(name, region string)
	}); ok {
		if n, err := newTrialNode(map[string]any{
			"name": "trial-fallback", "type": "vless", "server": "fb.example.com",
			"port": 443, "uuid": "00000000-0000-0000-0000-000000000000",
			"tls": true, "network": "ws", "servername": "fb.example.com",
			"ws-opts": map[string]any{"path": "/"},
		}); err == nil {
			fb.PushFallback(n, "trial-fallback", []string{"192.0.2.1", "192.0.2.2"})
			fb.AddRegionMember("trial-fallback", "HK")
		}
	}
	if n, err := newTrialNode(map[string]any{
		"name": "trial-chained", "type": "trojan", "server": "chain.example.com",
		"port": 443, "sni": "chain.example.com",
		"dialer-proxy": "trial-hk-1",
	}); err == nil {
		gen.Push(n, "trial-chained")
	}
	if n, err := newTrialNode(map[string]any{
		"name": "trial-warp", "type": "masque", "server": "192.0.2.3",
		"port": 443,
		"ip":   "192.0.2.4/32", "network": "h3", "udp": true, "mtu": 1280,
	}); err == nil {
		gen.Push(n, "trial-warp")
	}
	_, err := gen.Generate(format.FormatConfig(raw))
	return err
}

func formatReadError(c *gin.Context, err error) {
	log.Error().Err(err).Msg("format-config: failed to load config")
	c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load format config"})
}

// Only a missing row may use the factory template. Otherwise the editor
// would replace a valid custom template after a failed read. The ETag is
// derived from the same read as the entry: fingerprinting a second read
// could pair this body with another save's ETag and defeat If-Match.
func (h *FormatConfigHandler) toEntry(c *gin.Context, name string, factory format.FormatFactory) (api.FormatConfigEntry, string, error) {
	entry := api.FormatConfigEntry{FormatName: name}
	var row model.FormatConfig
	err := h.db.WithContext(c.Request.Context()).First(&row, "format_name = ?", name).Error
	var data []byte
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		data = factory.DefaultConfig()
	case err != nil:
		return entry, "", err
	default:
		data = []byte(row.Config)
		entry.UpdatedAt = &row.UpdatedAt
	}
	if err := json.Unmarshal(data, &entry.Config); err != nil || entry.Config == nil {
		return entry, "", fmt.Errorf("invalid configuration for %s", name)
	}
	return entry, formatConfigETagValue(data), nil
}
