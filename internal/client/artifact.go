package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	av1 "github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/creasty/defaults"
)

// ReleaseLeaseDuration is the M1 lease window for a release audit's pending state.
const ReleaseLeaseDuration = 30 * time.Second

// ArtifactConfig configures the upstream connection and release-write deadline.
type ArtifactConfig struct {
	Endpoint, ServiceAPIKey string
	Timeout                 time.Duration `default:"30s"` // Timeout bounds requests to Artifact Store.
	PutAliasTimeout         time.Duration `default:"15s"` // PutAliasTimeout bounds alias writes and must be shorter than the release lease.
}

// Validate checks the Artifact Store endpoint, credential and timeout settings.
func (cfg ArtifactConfig) Validate() error {
	endpoint, err := url.Parse(cfg.Endpoint)
	key := cfg.ServiceAPIKey
	switch {
	case err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.ForceQuery || endpoint.RawQuery != "" || endpoint.Fragment != "":
		return errors.New("Artifact.Endpoint must be an absolute HTTP(S) URL")
	case key == "" || strings.TrimSpace(key) != key || strings.ContainsAny(key, "\r\n"):
		return errors.New("Artifact.ServiceAPIKey must be a nonblank key without whitespace")
	case cfg.Timeout < 0:
		return errors.New("Artifact.Timeout must be non-negative")
	case cfg.PutAliasTimeout < 0 || cfg.PutAliasTimeout >= ReleaseLeaseDuration:
		return fmt.Errorf("Artifact.PutAliasTimeout must be < %s", ReleaseLeaseDuration)
	}
	return nil
}

// ArtifactIdentity carries verified caller and scope IDs. An empty project ID selects tenant-shared storage.
type ArtifactIdentity struct {
	TenantID, ProjectID, ActorID, RequestID string
}

// Artifact uses the service credential and per-call verified identity for shared resources.
type Artifact struct {
	*av1.Client
	serviceAPIKey   string
	putAliasTimeout time.Duration
}

// NewArtifact constructs an Artifact Store client with the supplied peer settings.
func NewArtifact(cfg ArtifactConfig) (*Artifact, error) {
	if err := defaults.Set(&cfg); err != nil {
		return nil, fmt.Errorf("default artifact configuration: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	sdk, err := av1.NewClient(av1.ClientConfig{Endpoint: cfg.Endpoint, Timeout: cfg.Timeout})
	if err != nil {
		return nil, err
	}
	return &Artifact{Client: sdk, serviceAPIKey: cfg.ServiceAPIKey, putAliasTimeout: cfg.PutAliasTimeout}, nil
}

// WithIdentity adds the service credential and verified caller scope to an SDK request.
func (c *Artifact) WithIdentity(ctx context.Context, identity ArtifactIdentity) context.Context {
	requestIdentity := av1.RequestIdentity{
		BearerToken: c.serviceAPIKey, TenantID: identity.TenantID,
		PropagatedUserID: identity.ActorID, RequestID: identity.RequestID,
	}
	if identity.ProjectID != "" {
		requestIdentity.ProjectID = &identity.ProjectID
	}
	return av1.WithRequestIdentity(ctx, requestIdentity)
}

// PutAlias updates an alias using the requested revision and short write deadline.
func (c *Artifact) PutAlias(ctx context.Context, req *av1.PutAliasRequest) (*av1.AliasResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.putAliasTimeout)
	defer cancel()
	return c.Client.PutAlias(ctx, req)
}

// ErrAliasNotFound preserves the upstream details for an alias with no revision.
type ErrAliasNotFound struct{ Detail *av1.ErrorResponse }

// Error returns the upstream alias-not-found message.
func (e *ErrAliasNotFound) Error() string { return e.Detail.Error() }

// Unwrap returns the original response for error inspection.
func (e *ErrAliasNotFound) Unwrap() error { return e.Detail }

// GetAlias reads an alias and identifies the upstream alias-not-found response.
func (c *Artifact) GetAlias(ctx context.Context, req *av1.GetAliasRequest) (*av1.AliasResponse, error) {
	alias, err := c.Client.GetAlias(ctx, req)
	if detail, ok := errors.AsType[*av1.ErrorResponse](err); ok && detail.Status == http.StatusNotFound &&
		detail.Code == "AliasNotFound" {
		return nil, &ErrAliasNotFound{Detail: detail}
	}
	return alias, err
}

// IsOperationOutcomeUnknown reports whether Artifact Store could not confirm a write outcome.
func IsOperationOutcomeUnknown(err error) bool {
	detail, ok := errors.AsType[*av1.ErrorResponse](err)
	return ok && detail.Code == av1.CodeOperationOutcomeUnknown
}
