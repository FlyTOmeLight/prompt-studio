package prompt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/constants"
	core "github.com/FlyTOmeLight/server-go/pkg"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/middleware"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
)

const (
	kindPrompt  = "prompt"
	kindSnippet = "snippet"
)

type Controller struct {
	db       *gorm.DB
	tenant   *tenantv1.Client
	artifact *client.Artifact
}

func New(db *gorm.DB, tenant *tenantv1.Client, artifact *client.Artifact) *Controller {
	return &Controller{db: db, tenant: tenant, artifact: artifact}
}

type operation func(*request) (any, error)

func (s *Controller) RegisterRoutes(parent *core.RouterGroup) {
	group := parent.Group("/v1/tenants/:tid/projects/:pid/prompts")
	for _, route := range []struct {
		method, path string
		action       tenantv1.AccessAction
		idempotent   bool
		status       int
		run          operation
	}{
		{method: "POST", path: "", action: tenantv1.AccessWrite, idempotent: true, status: 201, run: s.createAsset},
		{method: "GET", path: "", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.listAssets},
		{method: "GET", path: "/:id", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.getAsset},
		{method: "PATCH", path: "/:id", action: tenantv1.AccessWrite, idempotent: false, status: 200, run: s.updateAsset},
		{method: "POST", path: "/:id/archive", action: tenantv1.AccessManage, idempotent: true, status: 200, run: s.archiveAsset},
		{method: "GET", path: "/:id/drafts", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.listDrafts},
		{method: "POST", path: "/:id/drafts", action: tenantv1.AccessWrite, idempotent: true, status: 201, run: s.createDraft},
		{method: "GET", path: "/:id/drafts/:draftID", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.getDraft},
		{method: "PUT", path: "/:id/drafts/:draftID", action: tenantv1.AccessWrite, idempotent: true, status: 200, run: s.updateDraft},
		{method: "DELETE", path: "/:id/drafts/:draftID", action: tenantv1.AccessWrite, idempotent: false, status: 204, run: s.deleteDraft},
		{method: "POST", path: "/:id/versions", action: tenantv1.AccessWrite, idempotent: true, status: 201, run: s.publishVersion},
		{method: "GET", path: "/:id/versions", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.listVersions},
		{method: "GET", path: "/:id/versions/:number", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.getVersion},
		{method: "GET", path: "/:id/dependents", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.dependents},
		{method: "POST", path: "/:id/render", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.render},
		{method: "POST", path: "/:id/resolve", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.resolve},
		{method: "GET", path: "/:id/resolve", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.resolve},
		{method: "GET", path: "/:id/aliases", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.listAliases},
		{method: "POST", path: "/:id/aliases/:alias/compatibility", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.previewCompatibility},
		{method: "POST", path: "/:id/aliases/:alias/promote", action: tenantv1.AccessWrite, idempotent: true, status: 200, run: s.release("promote")},
		{method: "POST", path: "/:id/aliases/:alias/rollback", action: tenantv1.AccessWrite, idempotent: true, status: 200, run: s.release("rollback")},
		{method: "GET", path: "/:id/audits", action: tenantv1.AccessRead, idempotent: false, status: 200, run: s.listAudits},
		{method: "POST", path: "/:id/audits/:auditID/resolve", action: tenantv1.AccessManage, idempotent: true, status: 200, run: s.resolveAudit},
	} {
		handlers := []core.HandlerFunc{middleware.TenantAuthorization(tenantv1.AuthorizationConfig{
			Client: s.tenant, Action: route.action, RequireTenant: true,
		})}
		if route.idempotent {
			handlers = append(handlers, middleware.RequireIdempotencyKey)
		}
		group.Handle(route.method, route.path, append(handlers, s.handle(route.status, route.run))...)
	}
}

type request struct {
	http     *core.Context
	ctx      context.Context
	identity client.ArtifactIdentity
	asset    *table.PromptAsset
}

func (s *Controller) handle(status int, run operation) core.HandlerFunc {
	return func(c *core.Context) {
		ctx := c.Request.Context()
		auth, ok := tenantv1.AuthorizationFromContext(ctx)
		if !ok || auth.Principal == nil || auth.Principal.ID == "" || auth.TenantID == nil ||
			auth.ProjectID == nil ||
			*auth.TenantID != c.Param("tid") ||
			*auth.ProjectID != c.Param("pid") {
			middleware.AbortWithError(
				c,
				503,
				"IDENTITY_UNAVAILABLE",
				"Verified project identity unavailable",
				nil,
			)
			return
		}
		r := &request{http: c, ctx: ctx, identity: client.ArtifactIdentity{
			TenantID: *auth.TenantID, ProjectID: *auth.ProjectID, ActorID: auth.Principal.ID,
			RequestID: c.GetString(constants.KeyRequestID),
		}}
		if rawID := c.Param("id"); rawID != "" {
			id, err := uuid.Parse(rawID)
			if err != nil {
				writeError(c, notFound("Asset"))
				return
			}
			r.asset, err = table.GetPromptAsset(ctx, s.db, r.identity.TenantID, &r.identity.ProjectID, id)
			if err != nil {
				writeError(c, err)
				return
			}
		}
		value, err := run(r)
		if err != nil {
			writeError(c, err)
			return
		}
		if status == http.StatusNoContent {
			c.Status(status)
			return
		}
		c.JSON(status, value)
	}
}

func (r *request) key() string {
	return middleware.DeriveRequestKey(
		r.identity.ActorID,
		r.http.Request.URL.Path,
		r.http.GetHeader(middleware.IdempotencyKeyHeader),
	)
}

func (r *request) path() artifactv1.ArtifactPath {
	return artifactv1.ArtifactPath{ArtifactID: r.asset.ArtifactID}
}

func (r *request) writable() error {
	if r.asset.ArchivedAt != nil {
		return failure(409, "ArtifactArchived", "Asset is archived")
	}
	return nil
}

func (s *Controller) requireManage(r *request) error {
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
		return failure(503, "IDENTITY_UNAVAILABLE", "Project permission check unavailable")
	}
	if !res.Allowed {
		return failure(403, "ForbiddenManageRequired", "Project manage permission required")
	}
	if res.TenantID != r.identity.TenantID || res.ProjectID != r.identity.ProjectID {
		return failure(503, "IDENTITY_UNAVAILABLE", "Verified project identity unavailable")
	}
	return nil
}

func readJSON(r *request, target any) error {
	body := http.MaxBytesReader(r.http.Writer, r.http.Request.Body, 1<<20)
	dec := json.NewDecoder(body)
	dec.UseNumber()
	if err := dec.Decode(target); err != nil {
		var size *http.MaxBytesError
		var spec *promptspec.Error
		switch {
		case errors.As(err, &size):
			return failure(413, "PayloadTooLarge", "Request body exceeds the limit")
		case errors.As(err, &spec):
			return spec
		default:
			return invalid("Invalid JSON request body")
		}
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return invalid("Request body must contain one JSON object")
	}
	return nil
}

func page(r *request) (artifactv1.PageQuery, error) {
	p := artifactv1.PageQuery{Limit: 20, Cursor: r.http.Query("cursor")}
	if raw, ok := r.http.GetQuery("limit"); ok {
		var err error
		p.Limit, err = strconv.Atoi(raw)
		if err != nil || p.Limit < 1 || p.Limit > 100 {
			return p, invalid("limit must be between 1 and 100")
		}
	}
	return p, nil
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

type apiError struct {
	status        int
	code, message string
	details       map[string]any
}

func (e *apiError) Error() string { return e.code + ": " + e.message }

func failure(status int, code, message string) *apiError {
	return &apiError{status: status, code: code, message: message}
}

func invalid(message string) *apiError { return failure(400, "InvalidParameter", message) }

func notFound(resource string) *apiError {
	return failure(404, "ResourceNotFound", resource+" not found")
}

func writeError(c *core.Context, err error) {
	var api *apiError
	var spec *promptspec.Error
	switch {
	case errors.As(err, &api):
	case errors.As(err, &spec):
		status := http.StatusBadRequest
		if spec.Code == promptspec.PayloadTooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		api = failure(status, string(spec.Code), spec.Message)
		if spec.Path != "" {
			api.details = map[string]any{"field": spec.Path}
		}
	case errors.Is(err, gorm.ErrRecordNotFound):
		api = notFound("Resource")
	default:
		slog.ErrorContext(
			c.Request.Context(),
			"Prompt Studio operation failed",
			"requestId",
			c.GetString(constants.KeyRequestID),
			"error",
			err,
		)
		api = failure(500, "InternalError", "Internal server error")
	}
	middleware.AbortWithError(c, api.status, api.code, api.message, api.details)
}

func artifactError(err error) *apiError {
	var existing *apiError
	if errors.As(err, &existing) {
		return existing
	}
	var upstream *artifactv1.ErrorResponse
	if !errors.As(err, &upstream) {
		return failure(503, "ArtifactStoreUnavailable", "Artifact Store unavailable")
	}
	return artifactFailure(upstream.Status, upstream.Code, upstream.Message)
}

func artifactFailure(status int, code, message string) *apiError {
	switch status {
	case 400:
		return invalid("Artifact Store rejected the request")
	case 403:
		return failure(403, "ACCESS_DENIED", "Artifact Store denied access")
	case 404, 410:
		return notFound("Artifact Store resource")
	case 409:
		switch code {
		case "IdempotentParameterMismatch", "IdempotencyKeyConflict":
			return failure(409, "IdempotentParameterMismatch", message)
		case "ResourceAlreadyExists", "AssetNameConflict", artifactv1.CodeArtifactNameConflict:
			return failure(409, "ResourceAlreadyExists", message)
		case artifactv1.CodeArtifactArchived:
			return failure(409, "ArtifactArchived", message)
		default:
			return failure(409, "RevisionConflict", message)
		}
	case 413:
		return failure(413, "PayloadTooLarge", "Artifact payload exceeds the limit")
	case 422:
		return failure(422, "UnprocessableEntity", "Artifact Store could not process the request")
	default:
		return failure(503, "ArtifactStoreUnavailable", "Artifact Store unavailable")
	}
}

func draftError(err error) *apiError {
	api := artifactError(err)
	if api.code == artifactv1.CodeRevisionConflict {
		return failure(409, "RevisionConflict", "Draft revision changed")
	}
	return api
}

func isMissing(err error) bool {
	var upstream *artifactv1.ErrorResponse
	return errors.As(err, &upstream) && (upstream.Status == 404 || upstream.Status == 410)
}
