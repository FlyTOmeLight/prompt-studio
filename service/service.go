package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/server-go/host"
	core "github.com/FlyTOmeLight/server-go/pkg"

	"github.com/FlyTOmeLight/prompt-studio/internal/app/prompt"
	"github.com/FlyTOmeLight/prompt-studio/internal/client"
)

var _ host.Service = (*Service)(nil)

// Service owns the peer clients and the release reconciler.
type Service struct {
	controller        *prompt.Controller
	tenant            *tenantv1.Client
	artifact          *client.Artifact
	reconcileInterval time.Duration

	mu        sync.Mutex
	cancel    context.CancelFunc
	done      chan struct{}
	stopped   bool
	closeOnce sync.Once
	closeErr  error
}

func (s *Service) RegisterRoutes(group *core.RouterGroup) error {
	s.controller.RegisterRoutes(group)
	return nil
}

func (s *Service) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return errors.New("Prompt Studio service has stopped")
	}
	if s.done != nil {
		return nil
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		s.controller.RunReconciler(ctx, s.reconcileInterval)
	}()
	return nil
}

func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	done := s.done
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.closeOnce.Do(func() { s.closeErr = errors.Join(s.artifact.Close(), s.tenant.Close()) })
	return s.closeErr
}
