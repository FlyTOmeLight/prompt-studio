package service

import (
	"errors"
	"strings"
	"time"

	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/server-go/db"
)

// Config holds the independent Prompt Studio server configuration.
type Config struct {
	// DB configures PostgreSQL and optional schema migration.
	DB db.Config

	// ForgeTenant configures access to Forge Tenant.
	ForgeTenant tenantv1.Config

	// Artifact configures access to Artifact Store.
	Artifact ArtifactConfig

	// ReleaseReconcileInterval is the interval between expired lease checks.
	ReleaseReconcileInterval time.Duration
}

// Validate checks the required process configuration before opening resources.
func (cfg Config) Validate() error {
	if cfg.DB.Driver != db.DriverPostgreSQL {
		return errors.New("Prompt Studio requires DB.Driver = PostgreSQL")
	}
	if strings.TrimSpace(cfg.DB.DSN) == "" && (cfg.DB.Host == "" || cfg.DB.User == "" || cfg.DB.DB == "") {
		return errors.New("DB.DSN or DB.Host, DB.User and DB.DB are required")
	}
	if strings.TrimSpace(cfg.ForgeTenant.Endpoint) == "" || strings.TrimSpace(cfg.ForgeTenant.ServiceAPIKey) == "" {
		return errors.New("ForgeTenant.Endpoint and ForgeTenant.ServiceAPIKey are required")
	}
	if cfg.ForgeTenant.Timeout < 0 {
		return errors.New("ForgeTenant.Timeout must be non-negative")
	}
	if cfg.ReleaseReconcileInterval < 0 {
		return errors.New("ReleaseReconcileInterval must be non-negative")
	}
	return cfg.Artifact.Validate()
}
