package handler

import (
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
)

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

// formatConfigETag fingerprints the stored config document (or the factory
// default when no row exists).
func (h *FormatConfigHandler) formatConfigETag(c *gin.Context, formatName string, factory format.FormatFactory) (string, error) {
	var row model.FormatConfig
	err := h.db.WithContext(c.Request.Context()).First(&row, "format_name = ?", formatName).Error
	data := factory.DefaultConfig()
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
	case err != nil:
		return "", err
	default:
		if row.Config != "" {
			data = []byte(row.Config)
		}
	}
	return formatConfigETagValue(data), nil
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

	// Optimistic concurrency (reaudit5 L6): a client that read the config
	// sends If-Match with the ETag it saw; a mismatch means someone else
	// saved in between and this write would silently clobber theirs.
	// Clients that send no If-Match keep the old last-write-wins behaviour.
	if expected := c.GetHeader("If-Match"); expected != "" {
		current, err := h.formatConfigETag(c, formatName, factory)
		if err != nil {
			formatReadError(c, err)
			return
		}
		if expected != current {
			c.JSON(http.StatusConflict, gin.H{"error": "format config changed; reload before saving"})
			return
		}
	}

	// Trial-generate before persisting: JSON validity alone let a config
	// that breaks generation save cleanly and fail every subscription
	// request afterwards (verify V-FormatConfig).
	if err := trialGenerate(factory, raw); err != nil {
		log.Warn().Err(err).Str("format", formatName).Msg("format-config: trial generation failed")
		c.JSON(http.StatusBadRequest, gin.H{"error": "config fails trial generation: " + err.Error()})
		return
	}

	now := time.Now()
	row := model.FormatConfig{
		FormatName: formatName,
		Config:     string(raw),
		UpdatedAt:  now,
	}
	if err := h.db.WithContext(c.Request.Context()).Save(&row).Error; err != nil {
		log.Error().Err(err).Str("format", formatName).Msg("format-config: save failed")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save format config"})
		return
	}

	c.Header("ETag", formatConfigETagValue(raw))
	c.JSON(http.StatusOK, api.FormatConfigEntry{FormatName: formatName, Config: req.Config, UpdatedAt: &row.UpdatedAt})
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
			"port": 443, "password": "trial-password", "sni": "hk2.example.com",
		}},
		{"trial-jp-1", "JP", map[string]any{
			"name": "trial-jp-1", "type": "ss", "server": "jp.example.com",
			"port": 8388, "cipher": "aes-256-gcm", "password": "trial-password",
		}},
		{"trial-us-1", "US", map[string]any{
			"name": "trial-us-1", "type": "vmess", "server": "us.example.com",
			"port": 443, "uuid": "00000000-0000-0000-0000-000000000000",
			"alterId": 0, "cipher": "auto", "tls": true, "network": "ws",
			"servername": "us.example.com", "ws-opts": map[string]any{"path": "/"},
		}},
	}
	for _, f := range fixtures {
		n, err := node.New(f.raw)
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
