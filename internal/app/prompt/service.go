package prompt

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

// Service implements tenant- and project-scoped prompt operations.
type Service struct {
	db       *gorm.DB
	tenant   *tenantv1.Client
	artifact *client.Artifact
}

// NewService builds the prompt operations with their database and peer clients.
func NewService(db *gorm.DB, tenant *tenantv1.Client, artifact *client.Artifact) *Service {
	return &Service{db: db, tenant: tenant, artifact: artifact}
}

type request struct {
	ctx        context.Context
	identity   client.ArtifactIdentity
	asset      *table.PromptAsset
	requestKey string
}

func (s *Service) newRequest(
	ctx context.Context,
	assetID, requestID, path, key string,
) (*request, error) {
	auth, ok := tenantv1.AuthorizationFromContext(ctx)
	if !ok || auth.Principal == nil || auth.Principal.ID == "" || auth.TenantID == nil ||
		*auth.TenantID == "" {
		return nil, failure(503, promptv1.CodeIdentityUnavailable, "Verified scope unavailable")
	}
	r := &request{ctx: ctx, identity: client.ArtifactIdentity{
		TenantID: *auth.TenantID, ActorID: auth.Principal.ID, RequestID: requestID,
	}}
	if auth.ProjectID != nil {
		r.identity.ProjectID = *auth.ProjectID
	}
	if key != "" {
		r.requestKey = scopedRequestKey(r.identity, path, key)
	}
	if assetID != "" {
		id, err := uuid.Parse(assetID)
		if err != nil {
			return nil, notFound("Asset")
		}
		r.asset, err = table.GetPromptAsset(
			ctx,
			s.db,
			r.identity.TenantID,
			projectPointer(r.identity.ProjectID),
			id,
		)
		if err != nil {
			return nil, err
		}
	}
	return r, nil
}

func projectPointer(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

func sameProject(projectID *string, expected string) bool {
	if expected == "" {
		return projectID == nil
	}
	return projectID != nil && *projectID == expected
}

func (r *request) key() string { return r.requestKey }

func artifactPage(page promptv1.PageQuery) artifactv1.PageQuery {
	return artifactv1.PageQuery{Limit: page.Limit, Cursor: page.Cursor}
}

func (r *request) path() artifactv1.ArtifactPath {
	return artifactv1.ArtifactPath{ArtifactID: r.asset.ArtifactID}
}

func (r *request) writable() error {
	if r.asset.ArchivedAt != nil {
		return failure(409, promptv1.CodeArtifactArchived, "Asset is archived")
	}
	return nil
}

func (s *Service) canReadScope(r *request, projectID string) (bool, error) {
	access, err := s.tenant.CheckAccess(r.ctx, &tenantv1.CheckAccessRequest{
		TenantID: r.identity.TenantID, ProjectID: projectID,
		UserID: r.identity.ActorID, Action: tenantv1.AccessRead,
	})
	if err != nil || (access.Allowed &&
		(access.TenantID != r.identity.TenantID || access.ProjectID != projectID)) {
		return false, failure(503, promptv1.CodeIdentityUnavailable, "Scope read permission check unavailable")
	}
	return access.Allowed, nil
}

func (s *Service) requireManage(r *request) error {
	res, err := s.tenant.CheckAccess(r.ctx, &tenantv1.CheckAccessRequest{
		TenantID:  r.identity.TenantID,
		ProjectID: r.identity.ProjectID,
		UserID:    r.identity.ActorID,
		Action:    tenantv1.AccessManage,
	})
	if err != nil {
		var access *tenantv1.Error
		if errors.As(err, &access) && access.Status < 500 {
			return failure(access.Status, access.Code, access.Message)
		}
		return failure(503, promptv1.CodeIdentityUnavailable, "Scope permission check unavailable")
	}
	if !res.Allowed {
		return failure(
			403,
			promptv1.CodeForbiddenManageRequired,
			"Manage permission required in the selected scope",
		)
	}
	if res.TenantID != r.identity.TenantID || res.ProjectID != r.identity.ProjectID {
		return failure(503, promptv1.CodeIdentityUnavailable, "Verified scope unavailable")
	}
	return nil
}

func positive(raw string) (int64, error) {
	if raw == "" || strings.Trim(raw, "0123456789") != "" {
		return 0, invalid("Expected a positive integer")
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		return 0, invalid("Expected a positive integer")
	}
	return n, nil
}
