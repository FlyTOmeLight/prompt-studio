package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/FlyTOmeLight/server-go/app"
	"github.com/FlyTOmeLight/server-go/conf"
	"github.com/FlyTOmeLight/server-go/db"
	_ "github.com/FlyTOmeLight/server-go/db/postgres"
	_ "github.com/FlyTOmeLight/server-go/httpintegration"
	_ "github.com/FlyTOmeLight/server-go/metrics"
	core "github.com/FlyTOmeLight/server-go/pkg"
)

// Build wires PostgreSQL, readiness and the Prompt Studio service.
func Build(ctx context.Context, runtime *app.Runtime, cfg *Config) error {
	if cfg == nil {
		return errors.New("Prompt Studio config is required")
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	database := &db.Module{Config: &cfg.DB}
	if err := runtime.Initialize(ctx, database); err != nil {
		return fmt.Errorf("initialize PostgreSQL: %w", err)
	}
	pool, err := database.DB.DB()
	if err != nil {
		return fmt.Errorf("get PostgreSQL readiness pool: %w", err)
	}
	if err := runtime.RegisterHealthCheck("postgres", pool.PingContext); err != nil {
		return err
	}

	service, err := New(ctx, database.DB, Options{
		AgenticKit:        cfg.AgenticKit,
		LLM:               cfg.LLM,
		AutoMigrate:       cfg.DB.AutoMigrate,
		TenantConfig:      cfg.ForgeTenant,
		ArtifactConfig:    cfg.Artifact,
		ReconcileInterval: cfg.ReleaseReconcileInterval,
	})
	if err != nil {
		return err
	}
	if err := runtime.AddService(service); err != nil {
		return errors.Join(err, service.Stop(ctx))
	}
	return nil
}

// SetupHTTP keeps enabled diagnostics on the framework's admin listener.
func SetupHTTP(_ *core.Engine, config *conf.Config) error {
	server := config.HTTPServer
	if (server.MetricsEnable || server.PprofEnable) && server.AdminListen == "" {
		return errors.New("HTTPServer.AdminListen is required when metrics or pprof is enabled")
	}
	return nil
}
