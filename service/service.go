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
	core "github.com/FlyTOmeLight/server-go/pkg"

	"github.com/FlyTOmeLight/prompt-studio/internal/app/prompt"
	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/schema"
)

// ArtifactConfig and Artifact configure and share the upstream client.
type (
	AgenticConfig = client.AgenticConfig

	LLMConfig = client.LLMConfig

	ArtifactConfig = client.ArtifactConfig

	Artifact = client.Artifact
)

// NewArtifact creates the upstream client for composed services.
func NewArtifact(cfg ArtifactConfig) (*Artifact, error) { return client.NewArtifact(cfg) }

// Options configures Prompt Studio when composing it into a server-go host.
type Options struct {
	AgenticKit        AgenticConfig
	LLM               LLMConfig
	AutoMigrate       bool             // AutoMigrate creates the Prompt Studio tables before registering the service.
	Tenant            *tenantv1.Client // Tenant is an optional borrowed Forge Tenant client.
	Artifact          *Artifact        // Artifact is an optional borrowed Artifact Store client.
	TenantConfig      tenantv1.Config  // TenantConfig is used to create a client when Tenant is nil.
	ArtifactConfig    ArtifactConfig   // ArtifactConfig is used to create a client when Artifact is nil.
	ReconcileInterval time.Duration    // ReconcileInterval defaults to five seconds and rounds up to whole seconds.
}

// Service registers Prompt Studio routes and runs release reconciliation.
type Service struct {
	controller       *prompt.Controller
	tasks            *cron.TaskManager
	closePeers       func() error
	lifecycleMu      sync.Mutex
	started, stopped bool
}

// New creates a service with PostgreSQL, borrowing injected clients and owning clients it creates.
func New(ctx context.Context, database *db.DB, options Options) (_ *Service, err error) {
	if database == nil || database.Dialector == nil || database.Dialector.Name() != "postgres" {
		return nil, errors.New("Prompt Studio requires a PostgreSQL database")
	}
	if options.ReconcileInterval < 0 {
		return nil, errors.New("ReconcileInterval must be non-negative")
	}
	llm, err := client.NewLLM(options.LLM)
	if err != nil {
		return nil, err
	}
	if options.AgenticKit.ServiceAPIKey == "" {
		options.AgenticKit.ServiceAPIKey = options.TenantConfig.ServiceAPIKey
	}
	agentic, err := client.NewAgentic(options.AgenticKit)
	if err != nil {
		return nil, err
	}
	closeTenant, closeArtifact := noClose, noClose
	closePeers := sync.OnceValue(func() error { return errors.Join(closeArtifact(), closeTenant()) })
	defer func() {
		if err != nil {
			err = errors.Join(err, closePeers())
		}
	}()
	tenant, artifact := options.Tenant, options.Artifact
	if tenant == nil {
		if tenant, err = tenantv1.New(options.TenantConfig); err != nil {
			return nil, fmt.Errorf("initialize ForgeTenant: %w", err)
		}
		closeTenant = tenant.Close
	}
	if artifact == nil {
		if artifact, err = NewArtifact(options.ArtifactConfig); err != nil {
			return nil, fmt.Errorf("initialize Artifact: %w", err)
		}
		closeArtifact = artifact.Close
	}
	if options.AutoMigrate {
		if err = schema.Init(ctx, database); err != nil {
			return nil, err
		}
	}
	application := prompt.NewService(database, tenant, artifact, llm, agentic)
	tasks, err := application.NewReconcileManager(options.ReconcileInterval)
	if err != nil {
		return nil, err
	}
	return &Service{controller: prompt.NewController(application), tasks: tasks, closePeers: closePeers}, nil
}

func noClose() error { return nil }

// RegisterRoutes installs the Prompt Studio routes.
func (s *Service) RegisterRoutes(group *core.RouterGroup) error {
	s.controller.RegisterRoutes(group)
	return nil
}

// Start schedules reconciliation and queues the first scan immediately.
func (s *Service) Start(ctx context.Context) error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	switch err := ctx.Err(); {
	case err != nil:
		return err
	case s.stopped:
		return errors.New("Prompt Studio service has stopped")
	case s.started:
		return nil
	}
	if err := s.tasks.Start(ctx); err != nil {
		return err
	}
	err := s.tasks.Exec(ctx)
	s.started = err == nil
	return err
}

// Stop cancels and drains reconciliation before closing owned peer clients.
func (s *Service) Stop(ctx context.Context) error {
	s.lifecycleMu.Lock()
	s.stopped = true
	s.lifecycleMu.Unlock()
	if s.tasks == nil {
		return nil
	}
	if err := s.tasks.Stop(ctx); err != nil {
		return err
	}
	return s.closePeers()
}
