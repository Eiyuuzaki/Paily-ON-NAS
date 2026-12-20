package model

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// CFAccount is one Cloudflare account managed by the CF module.
// Activation is done by pasting a GitHub repo URL that hosts the worker
// source plus optionally an API token file reference; credentials never
// leave the NAS. The module is intentionally minimal: read-mostly.
type CFAccount struct {
	ID         uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`
	Name       string    `gorm:"not null" json:"name"`                // C, D, ...
	Role       string    `gorm:"not null;default:backup" json:"role"` // main | backup | asset
	WorkerURL  string    `gorm:"" json:"worker_url"`                  // full worker URL
	WorkerName string    `gorm:"" json:"worker_name"`
	Subdomain  string    `gorm:"" json:"subdomain"` // workers.dev subdomain
	// NodeHosts lists the hostnames (or suffixes) this account's Workers serve,
	// comma separated. A node whose TLS servername matches one is attributed to
	// this account. Deployment data: values live in the database, not the repo.
	NodeHosts string `gorm:"" json:"node_hosts"`
	UUID      string `gorm:"" json:"uuid"` // vless uuid
	// AccountTag binds this local account to one Cloudflare account ID. An
	// Analytics token may see several CF accounts; without a binding the
	// usage query silently billed the first one to this account (audit 6-1).
	// Empty means unbound: the first single-account resolution binds it.
	// NOT NULL DEFAULT '' — the column was first added nullable, so legacy
	// rows held NULL and the automatic binding's `account_tag = ''` CAS
	// matched none of them (observed 2026-12-20). db.Init backfills before
	// AutoMigrate applies this constraint.
	AccountTag string `gorm:"not null;default:''" json:"account_tag"`
	RepoURL    string `gorm:"" json:"repo_url"` // GitHub repo (activation)
	// No DB default: GORM treats a zero bool on a default-tagged field as
	// "use the default", which silently turned an explicit Enabled:false
	// into true (audit 8-1). The create handler supplies the default.
	Enabled     bool       `gorm:"not null" json:"enabled"`
	Health      string     `gorm:"not null;default:unknown" json:"health"` // ok | degraded | down | exhausted | unknown
	LastCheckAt *time.Time `gorm:"" json:"last_check_at"`
	Note        string     `gorm:"" json:"note"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

func (CFAccount) TableName() string { return "cf_accounts" }

// CFModuleConfig is stored in configs as JSON under cf_module.
type CFModuleConfig struct {
	Activated   bool   `json:"activated"`
	RepoURL     string `json:"repo_url"`
	ActivatedAt string `json:"activated_at,omitempty"`
}

// BeforeCreate sets the UUID primary key.
func (a *CFAccount) BeforeCreate(tx *gorm.DB) error {
	if a.ID == uuid.Nil {
		a.ID = uuid.New()
	}
	return nil
}
