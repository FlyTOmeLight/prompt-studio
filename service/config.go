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
	AgenticKit               AgenticConfig
	LLM                      LLMConfig
	DB                       db.Config       // DB configures PostgreSQL and optional schema migration.
	ForgeTenant              tenantv1.Config // ForgeTenant configures access to Forge Tenant.
	Artifact                 ArtifactConfig  // Artifact configures access to Artifact Store.
	ReleaseReconcileInterval time.Duration   // ReleaseReconcileInterval is the interval between expired lease checks.
}

// Validate checks the required process configuration before opening resources.
func (cfg Config) Validate() error {
	database, tenant := cfg.DB, cfg.ForgeTenant
	switch {
	case database.Driver != db.DriverPostgreSQL:
		return errors.New("Prompt Studio requires DB.Driver = PostgreSQL")
	case strings.TrimSpace(database.DSN) == "" && (database.Host == "" || database.User == "" || database.DB == ""):
		return errors.New("DB.DSN or DB.Host, DB.User and DB.DB are required")
	case strings.TrimSpace(tenant.Endpoint) == "" || strings.TrimSpace(tenant.ServiceAPIKey) == "":
		return errors.New("ForgeTenant.Endpoint and ForgeTenant.ServiceAPIKey are required")
	case tenant.Timeout < 0:
		return errors.New("ForgeTenant.Timeout must be non-negative")
	case cfg.ReleaseReconcileInterval < 0:
		return errors.New("ReleaseReconcileInterval must be non-negative")
	}
	if err := cfg.LLM.Validate(); err != nil {
		return err
	}
	if err := cfg.AgenticKit.Validate(); err != nil {
		return err
	}
	return cfg.Artifact.Validate()
}
