package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/creasty/defaults"
)

// ReleaseLeaseDuration is the M1 lease window for a release audit's pending state.
const ReleaseLeaseDuration = 30 * time.Second

type ArtifactConfig struct {
	Endpoint        string
	ServiceAPIKey   string
	Timeout         time.Duration `default:"30s"`
	PutAliasTimeout time.Duration `default:"15s"`
}

func (cfg ArtifactConfig) Validate() error {
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.ForceQuery || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return errors.New(
			"Artifact.Endpoint must be an absolute HTTP(S) URL without credentials, query, or fragment",
		)
	}
	if cfg.ServiceAPIKey == "" || strings.TrimSpace(cfg.ServiceAPIKey) != cfg.ServiceAPIKey ||
		strings.ContainsAny(cfg.ServiceAPIKey, "\r\n") {
		return errors.New(
			"Artifact.ServiceAPIKey must be a nonblank key without line breaks or surrounding whitespace",
		)
	}
	if cfg.Timeout < 0 {
		return errors.New("Artifact.Timeout must be non-negative")
	}
	if cfg.PutAliasTimeout < 0 || cfg.PutAliasTimeout >= ReleaseLeaseDuration {
		return fmt.Errorf(
			"Artifact.PutAliasTimeout must be non-negative and shorter than the %s release lease",
			ReleaseLeaseDuration,
		)
	}
	return nil
}

// ArtifactIdentity carries verified caller and scope IDs. An empty project ID selects tenant-shared storage.
type ArtifactIdentity struct {
	TenantID  string
	ProjectID string
	ActorID   string
	RequestID string
}

// Artifact uses the service credential and per-call verified identity for shared resources.
type Artifact struct {
	sdk             *artifactv1.Client
	serviceAPIKey   string
	putAliasTimeout time.Duration
}

func NewArtifact(cfg ArtifactConfig) (*Artifact, error) {
	if err := defaults.Set(&cfg); err != nil {
		return nil, fmt.Errorf("default artifact configuration: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	sdk, err := artifactv1.NewClient(artifactv1.ClientConfig{
		Endpoint: cfg.Endpoint,
		Timeout:  cfg.Timeout,
	})
	if err != nil {
		return nil, err
	}
	return &Artifact{sdk: sdk, serviceAPIKey: cfg.ServiceAPIKey, putAliasTimeout: cfg.PutAliasTimeout}, nil
}

func (c *Artifact) Close() error { return c.sdk.Close() }

func (c *Artifact) context(ctx context.Context, identity ArtifactIdentity) context.Context {
	requestIdentity := artifactv1.RequestIdentity{
		BearerToken:      c.serviceAPIKey,
		TenantID:         identity.TenantID,
		PropagatedUserID: identity.ActorID,
		RequestID:        identity.RequestID,
	}
	if identity.ProjectID != "" {
		requestIdentity.ProjectID = &identity.ProjectID
	}
	return artifactv1.WithRequestIdentity(ctx, requestIdentity)
}

func (c *Artifact) CreateArtifact(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.CreateArtifactRequest,
) (*artifactv1.ArtifactResponse, error) {
	return c.sdk.CreateArtifact(c.context(ctx, id), req)
}

func (c *Artifact) GetArtifact(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.GetArtifactRequest,
) (*artifactv1.ArtifactResponse, error) {
	return c.sdk.GetArtifact(c.context(ctx, id), req)
}

func (c *Artifact) ArchiveArtifact(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.ArchiveArtifactRequest,
) (*artifactv1.ArtifactResponse, error) {
	return c.sdk.ArchiveArtifact(c.context(ctx, id), req)
}

func (c *Artifact) CreateDraft(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.CreateDraftRequest,
) (*artifactv1.DraftResponse, error) {
	return c.sdk.CreateDraft(c.context(ctx, id), req)
}

func (c *Artifact) ListDrafts(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.ListDraftsRequest,
) (*artifactv1.ListDraftsResponse, error) {
	return c.sdk.ListDrafts(c.context(ctx, id), req)
}

func (c *Artifact) GetDraft(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.GetDraftRequest,
) (*artifactv1.DraftResponse, error) {
	return c.sdk.GetDraft(c.context(ctx, id), req)
}

func (c *Artifact) UpdateDraft(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.UpdateDraftRequest,
) (*artifactv1.UpdateDraftResponse, error) {
	return c.sdk.UpdateDraft(c.context(ctx, id), req)
}

func (c *Artifact) DeleteDraft(ctx context.Context, id ArtifactIdentity, req *artifactv1.DeleteDraftRequest) error {
	return c.sdk.DeleteDraft(c.context(ctx, id), req)
}

func (c *Artifact) CreateVersion(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.CreateVersionRequest,
) (*artifactv1.VersionResponse, error) {
	return c.sdk.CreateVersion(c.context(ctx, id), req)
}

func (c *Artifact) ListVersions(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.ListVersionsRequest,
) (*artifactv1.ListVersionsResponse, error) {
	return c.sdk.ListVersions(c.context(ctx, id), req)
}

func (c *Artifact) GetVersion(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.GetVersionRequest,
) (*artifactv1.VersionResponse, error) {
	return c.sdk.GetVersion(c.context(ctx, id), req)
}

func (c *Artifact) PutAlias(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.PutAliasRequest,
) (*artifactv1.AliasResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.putAliasTimeout)
	defer cancel()
	return c.sdk.PutAlias(c.context(ctx, id), req)
}

// ErrAliasNotFound preserves the upstream details while exposing a distinct type
// for release reconciliation to interpret as revision zero.
type ErrAliasNotFound struct {
	Detail *artifactv1.ErrorResponse
}

func (e *ErrAliasNotFound) Error() string { return e.Detail.Error() }

func (e *ErrAliasNotFound) Unwrap() error { return e.Detail }

func (c *Artifact) GetAlias(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.GetAliasRequest,
) (*artifactv1.AliasResponse, error) {
	alias, err := c.sdk.GetAlias(c.context(ctx, id), req)
	var detail *artifactv1.ErrorResponse
	if errors.As(err, &detail) && detail.Status == http.StatusNotFound && detail.Code == "AliasNotFound" {
		return nil, &ErrAliasNotFound{Detail: detail}
	}
	return alias, err
}

func IsOperationOutcomeUnknown(err error) bool {
	var detail *artifactv1.ErrorResponse
	return errors.As(err, &detail) && detail.Code == artifactv1.CodeOperationOutcomeUnknown
}

func (c *Artifact) Resolve(
	ctx context.Context,
	id ArtifactIdentity,
	req *artifactv1.ResolveRequest,
) (*artifactv1.ResolveResponse, error) {
	return c.sdk.Resolve(c.context(ctx, id), req)
}
