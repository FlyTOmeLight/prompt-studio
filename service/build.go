package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/server-go/app"
	"github.com/FlyTOmeLight/server-go/conf"
	"github.com/FlyTOmeLight/server-go/db"
	_ "github.com/FlyTOmeLight/server-go/db/postgres"
	_ "github.com/FlyTOmeLight/server-go/httpintegration"
	_ "github.com/FlyTOmeLight/server-go/metrics"
	core "github.com/FlyTOmeLight/server-go/pkg"

	"github.com/FlyTOmeLight/prompt-studio/internal/app/prompt"
	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/schema"
)

// Build assembles the use of PostgreSQL and the two trusted peer services.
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
	if cfg.DB.AutoMigrate {
		if err := schema.Init(ctx, database.DB); err != nil {
			return err
		}
	}
	pool, err := database.DB.DB()
	if err != nil {
		return fmt.Errorf("get PostgreSQL readiness pool: %w", err)
	}
	if err := runtime.RegisterHealthCheck("postgres", pool.PingContext); err != nil {
		return err
	}

	tenant, err := tenantv1.New(cfg.ForgeTenant)
	if err != nil {
		return fmt.Errorf("initialize ForgeTenant: %w", err)
	}
	artifact, err := client.NewArtifact(cfg.Artifact)
	if err != nil {
		return errors.Join(fmt.Errorf("initialize Artifact: %w", err), tenant.Close())
	}
	interval := cfg.ReleaseReconcileInterval
	if interval == 0 {
		interval = 5 * time.Second
	}
	service := &Service{
		controller: prompt.New(database.DB, tenant, artifact),
		tenant:     tenant, artifact: artifact, reconcileInterval: interval,
	}
	if err := runtime.AddService(service); err != nil {
		return errors.Join(err, service.Stop(ctx))
	}
	return nil
}

// SetupHTTP keeps enabled diagnostics on the framework's admin listener.
func SetupHTTP(_ *core.Engine, config *conf.Config) error {
	http := config.HTTPServer
	if (http.MetricsEnable || http.PprofEnable) && http.AdminListen == "" {
		return errors.New("HTTPServer.AdminListen is required when metrics or pprof is enabled")
	}
	return nil
}
