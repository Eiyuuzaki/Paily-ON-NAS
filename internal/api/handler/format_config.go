package handler

import (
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
	entry, err := h.toEntry(c, formatName, factory)
	if err != nil {
		formatReadError(c, err)
		return
	}
	c.JSON(http.StatusOK, entry)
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

	c.JSON(http.StatusOK, api.FormatConfigEntry{FormatName: formatName, Config: req.Config, UpdatedAt: &row.UpdatedAt})
}

// trialGenerate runs one generation with a synthetic node under the
// candidate config, so a config that parses as JSON but breaks the format's
// template or option handling is rejected at save time.
func trialGenerate(factory format.FormatFactory, raw []byte) error {
	gen := factory.NewGenerator()
	if n, err := node.New(map[string]any{
		"name":       "trial",
		"type":       "vless",
		"server":     "example.com",
		"port":       443,
		"uuid":       "00000000-0000-0000-0000-000000000000",
		"tls":        true,
		"network":    "ws",
		"servername": "example.com",
		"ws-opts":    map[string]any{"path": "/"},
	}); err == nil {
		gen.Push(n, "trial")
	}
	_, err := gen.Generate(format.FormatConfig(raw))
	return err
}

func formatReadError(c *gin.Context, err error) {
	log.Error().Err(err).Msg("format-config: failed to load config")
	c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load format config"})
}

// Only a missing row may use the factory template. Otherwise the editor
// would replace a valid custom template after a failed read.
func (h *FormatConfigHandler) toEntry(c *gin.Context, name string, factory format.FormatFactory) (api.FormatConfigEntry, error) {
	entry := api.FormatConfigEntry{FormatName: name}
	var row model.FormatConfig
	err := h.db.WithContext(c.Request.Context()).First(&row, "format_name = ?", name).Error
	var data []byte
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		data = factory.DefaultConfig()
	case err != nil:
		return entry, err
	default:
		data = []byte(row.Config)
		entry.UpdatedAt = &row.UpdatedAt
	}
	if err := json.Unmarshal(data, &entry.Config); err != nil || entry.Config == nil {
		return entry, fmt.Errorf("invalid configuration for %s", name)
	}
	return entry, nil
}
