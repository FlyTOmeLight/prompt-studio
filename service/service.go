package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/server-go/cron"
	"github.com/FlyTOmeLight/server-go/db"
	"github.com/FlyTOmeLight/server-go/host"
	core "github.com/FlyTOmeLight/server-go/pkg"

	"github.com/FlyTOmeLight/prompt-studio/internal/app/prompt"
	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/schema"
)

var _ host.Service = (*Service)(nil)

// ArtifactConfig describes the Prompt Studio connection to Artifact Store.
type ArtifactConfig = client.ArtifactConfig

// Artifact is the reusable Prompt Studio client for Artifact Store.
type Artifact = client.Artifact

// NewArtifact creates an Artifact Store client that can be shared by composed services.
func NewArtifact(config ArtifactConfig) (*Artifact, error) {
	return client.NewArtifact(config)
}

// Options configures Prompt Studio when composing it into a server-go host.
type Options struct {
	// AutoMigrate creates the Prompt Studio tables before registering the service.
	AutoMigrate bool

	// Tenant is an optional borrowed Forge Tenant client.
	Tenant *tenantv1.Client

	// Artifact is an optional borrowed Artifact Store client.
	Artifact *Artifact

	// TenantConfig is used to create a client when Tenant is nil.
	TenantConfig tenantv1.Config

	// ArtifactConfig is used to create a client when Artifact is nil.
	ArtifactConfig ArtifactConfig

	// ReconcileInterval schedules expired release lease checks. Zero uses five seconds.
	// The cron scheduler rounds positive fractional intervals up to the next second.
	ReconcileInterval time.Duration
}

// Service registers Prompt Studio routes and runs release reconciliation.
type Service struct {
	controller    *prompt.Controller
	tasks         *cron.TaskManager
	ownedTenant   *tenantv1.Client
	ownedArtifact *Artifact
	lifecycleMu   sync.Mutex
	started       bool
	stopped       bool
	closeOnce     sync.Once
	closeErr      error
}

// New creates a service with the caller's PostgreSQL database and options.
// It borrows injected clients and closes any clients it creates.
func New(ctx context.Context, database *db.DB, options Options) (_ *Service, err error) {
	if database == nil || database.Dialector == nil || database.Dialector.Name() != "postgres" {
		return nil, errors.New("Prompt Studio requires a PostgreSQL database")
	}
	if options.ReconcileInterval < 0 {
		return nil, errors.New("ReconcileInterval must be non-negative")
	}
	s := &Service{}
	defer func() {
		if err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			err = errors.Join(err, s.Stop(cleanupCtx))
		}
	}()

	tenant := options.Tenant
	if tenant == nil {
		tenant, err = tenantv1.New(options.TenantConfig)
		if err != nil {
			return nil, fmt.Errorf("initialize ForgeTenant: %w", err)
		}
		s.ownedTenant = tenant
	}
	artifact := options.Artifact
	if artifact == nil {
		artifact, err = NewArtifact(options.ArtifactConfig)
		if err != nil {
			return nil, fmt.Errorf("initialize Artifact: %w", err)
		}
		s.ownedArtifact = artifact
	}
	if options.AutoMigrate {
		if err := schema.Init(ctx, database); err != nil {
			return nil, err
		}
	}
	application := prompt.NewService(database, tenant, artifact)
	s.controller = prompt.NewController(application)
	s.tasks, err = application.NewReconcileManager(options.ReconcileInterval)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// RegisterRoutes adds the project-scoped Prompt Studio endpoints.
func (s *Service) RegisterRoutes(group *core.RouterGroup) error {
	s.controller.RegisterRoutes(group)
	return nil
}

// Start schedules reconciliation and queues the first scan immediately.
func (s *Service) Start(ctx context.Context) error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.stopped {
		return errors.New("Prompt Studio service has stopped")
	}
	if s.started {
		return nil
	}
	if err := s.tasks.Start(ctx); err != nil {
		return err
	}
	if err := s.tasks.Exec(ctx); err != nil {
		return err
	}
	s.started = true
	return nil
}

// Stop cancels and drains reconciliation before closing owned peer clients.
func (s *Service) Stop(ctx context.Context) error {
	s.lifecycleMu.Lock()
	s.stopped = true
	s.lifecycleMu.Unlock()
	if s.tasks != nil {
		if err := s.tasks.Stop(ctx); err != nil {
			return err
		}
	}
	s.closeOnce.Do(func() {
		if s.ownedArtifact != nil {
			s.closeErr = s.ownedArtifact.Close()
		}
		if s.ownedTenant != nil {
			s.closeErr = errors.Join(s.closeErr, s.ownedTenant.Close())
		}
	})
	return s.closeErr
}
