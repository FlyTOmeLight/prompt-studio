package prompt

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/constants"
	serrors "github.com/FlyTOmeLight/server-go/errors"
	core "github.com/FlyTOmeLight/server-go/pkg"
	"github.com/FlyTOmeLight/server-go/pkg/binder"
	"github.com/creasty/defaults"
	"github.com/go-playground/validator/v10"

	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

// Controller registers Prompt Studio HTTP routes and translates API requests and responses.
//
// @title Prompt Studio API
// @version 0.1.0
// @description Tenant- and project-scoped prompt assets, drafts, immutable versions and release aliases.
// @BasePath /
// @Accept json
// @Produce json
// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Bearer token accepted by Forge Tenant.
type Controller struct{ service *Service }

// NewController builds the HTTP entry points with the service's tenant authorizer.
func NewController(service *Service) *Controller { return &Controller{service: service} }

// RegisterRoutes registers prompt routes and their required Forge permissions.
func (c *Controller) RegisterRoutes(parent *core.RouterGroup) {
	g := parent.Group("/v1/prompts")
	auth := func(action tenantv1.AccessAction) core.HandlerFunc {
		cfg := tenantv1.AuthorizationConfig{
			Client: c.service.tenant, RequireTenant: true, Action: action,
			Scope: func(*http.Request) (tenantv1.Scope, error) { return tenantv1.Scope{}, nil },
		}
		proj := tenantv1.MiddlewareAuthorization(cfg)
		cfg.Action, cfg.TenantAction = "", action
		ten := tenantv1.MiddlewareAuthorization(cfg)
		return func(ctx *core.Context) {
			if len(ctx.Request.Header.Values(constants.HeaderProjectID)) > 0 {
				proj(ctx)
			} else {
				ten(ctx)
			}
		}
	}
	r, w, m := auth(tenantv1.AccessRead), auth(tenantv1.AccessWrite), auth(tenantv1.AccessManage)
	parent.POST("/v1/playground/run", r, c.RunPlayground)
	g.POST("/:id/versions/:number/evals/golden", w, c.RunGoldenEval)
	g.GET("/:id/versions/:number/evals", r, c.ListVersionEvals)
	g.GET("/:id/evals/:evalID", r, c.GetEvalRun)
	g.POST("", w, c.CreateAsset)
	g.GET("", r, c.ListAssets)
	g.GET("/:id", r, c.GetAsset)
	g.PATCH("/:id", w, c.UpdateAsset)
	g.POST("/:id/archive", m, c.ArchiveAsset)
	g.GET("/:id/drafts", r, c.ListDrafts)
	g.POST("/:id/drafts", w, c.CreateDraft)
	g.GET("/:id/drafts/:draftID", r, c.GetDraft)
	g.PUT("/:id/drafts/:draftID", w, c.UpdateDraft)
	g.DELETE("/:id/drafts/:draftID", w, c.DeleteDraft)
	g.POST("/:id/versions", w, c.PublishVersion)
	g.GET("/:id/versions", r, c.ListVersions)
	g.GET("/:id/versions/:number", r, c.GetVersion)
	g.GET("/:id/dependents", r, c.ListDependents)
	g.POST("/:id/render", r, c.Render)
	g.POST("/:id/resolve", r, c.Resolve)
	g.GET("/:id/resolve", r, c.ResolveByQuery)
	g.GET("/:id/aliases", r, c.ListAliases)
	g.POST("/:id/aliases/:alias/compatibility", r, c.CheckCompatibility)
	g.POST("/:id/aliases/:alias/"+string(promptv1.ReleaseActionPromote), w, c.Promote)
	g.POST("/:id/aliases/:alias/"+string(promptv1.ReleaseActionRollback), w, c.Rollback)
	g.POST("/:id/agent-rollout", w, c.AgentRollout)
	g.GET("/:id/metrics", r, c.GetPromptMetrics)
	g.GET("/:id/audits", r, c.ListAudits)
	g.POST("/:id/audits/:auditID/resolve", m, c.ResolveAudit)
}

func serve[T, O any](c *Controller, ctx *core.Context, status int, keyed bool,
	bind func(*core.Context) (T, error), run func(*request, T) (O, error),
) {
	var key string
	var err error
	if keyed {
		v := ctx.Request.Header.Values(promptv1.HeaderIdempotencyKey)
		if len(v) != 1 || strings.TrimSpace(v[0]) == "" || !utf8.ValidString(v[0]) ||
			utf8.RuneCountInString(v[0]) > 64 {
			err = invalid(promptv1.HeaderIdempotencyKey + " must contain 1 to 64 characters")
		} else {
			key = v[0]
		}
	}
	var r *request
	if err == nil {
		req := ctx.Request
		r, err = c.service.newRequest(req.Context(), ctx.Param("id"), requestID(ctx), req.URL.Path, key)
	}
	var in T
	if err == nil && bind != nil {
		in, err = bind(ctx)
	}
	var out O
	if err == nil {
		out, err = run(r, in)
	}
	switch {
	case err != nil:
		abortError(ctx, err)
	case status == http.StatusNoContent:
		ctx.Status(status)
	default:
		ctx.JSON(status, out)
	}
}

func unbound[O any](c *Controller, ctx *core.Context, keyed bool, run func(*request) (O, error)) {
	serve(c, ctx, 200, keyed, nil, func(r *request, _ struct{}) (O, error) { return run(r) })
}

func body[T, O any](c *Controller, ctx *core.Context, status int, keyed bool, run func(*request, T) (O, error)) {
	serve(c, ctx, status, keyed, bindBody[T], run)
}

func query[T, O any](c *Controller, ctx *core.Context, run func(*request, T) (O, error)) {
	serve(c, ctx, 200, false, bindQuery[T], run)
}

func bodyPath[P, T, O any](c *Controller, ctx *core.Context, keyed bool, run func(*request, P, T) (O, error)) {
	serve(c, ctx, 200, keyed, bindBody[T], func(r *request, in T) (O, error) {
		var path P
		if err := binder.Bind(ctx, &path).Uri().Error(); err != nil {
			var zero O
			return zero, err
		}
		return run(r, path, in)
	})
}

var bodyValidator = func() *validator.Validate { v := validator.New(); v.SetTagName("binding"); return v }()

func bindBody[T any](ctx *core.Context) (T, error) {
	var req T
	if err := defaults.Set(&req); err != nil {
		return req, err
	}
	var raw struct {
		json.RawMessage `form:"-" uri:"-"`
	}
	bindErr := binder.Bind(ctx, &raw).All().Error()
	dec := json.NewDecoder(bytes.NewReader(raw.RawMessage))
	dec.UseNumber()
	decErr := dec.Decode(&req)
	_, specErr := errors.AsType[*promptspec.Error](decErr)
	switch {
	case serrors.IsStatusCode(bindErr, http.StatusRequestEntityTooLarge):
		return req, bindErr
	case specErr:
		return req, decErr
	case decErr != nil:
		return req, invalid("Invalid JSON request body")
	case bindErr != nil:
		return req, invalid("Request body must contain one JSON object")
	}
	if err := bodyValidator.Struct(&req); err != nil {
		return req, invalid(err.Error())
	}
	return req, nil
}

func bindQuery[T any](ctx *core.Context) (T, error) {
	var req T
	if err := defaults.Set(&req); err != nil {
		return req, err
	}
	q := &core.Context{Request: &http.Request{URL: ctx.Request.URL}, Params: ctx.Params}
	err := binder.Bind(q, &req).All().Error()
	return req, err
}

// @Summary Create a prompt or snippet asset
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.CreateAssetRequest true "Request body"
// @Success 201 {object} promptv1.AssetResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts [post]
func (c *Controller) CreateAsset(ctx *core.Context) { body(c, ctx, 201, true, c.service.createAsset) }

// @Summary List assets in the selected scope
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param limit query integer false "Page size" default(20) minimum(1) maximum(100)
// @Param cursor query string false "Cursor from a previous page"
// @Param kind query string false "Asset kind" Enums(prompt,snippet)
// @Param promptType query string false "Prompt type" Enums(text,chat)
// @Param query query string false "Search name or description" maxlength(128)
// @Param includeArchived query boolean false "Include archived assets" default(false)
// @Success 200 {object} promptv1.ListAssetsResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts [get]
func (c *Controller) ListAssets(ctx *core.Context) { query(c, ctx, c.service.listAssets) }

// @Summary Get an asset
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Success 200 {object} promptv1.AssetResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id} [get]
func (c *Controller) GetAsset(ctx *core.Context) { unbound(c, ctx, false, c.service.getAsset) }

// @Summary Update asset metadata
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param request body promptv1.UpdateAssetRequest true "Request body"
// @Success 200 {object} promptv1.AssetResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id} [patch]
func (c *Controller) UpdateAsset(ctx *core.Context) { body(c, ctx, 200, false, c.service.updateAsset) }

// @Summary Archive an asset
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Success 200 {object} promptv1.AssetResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/archive [post]
func (c *Controller) ArchiveAsset(ctx *core.Context) { unbound(c, ctx, true, c.service.archiveAsset) }

// @Summary List drafts of an asset
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param limit query integer false "Page size, capped at 20 by the service" default(20) minimum(1) maximum(100)
// @Param cursor query string false "Cursor from a previous page"
// @Success 200 {object} promptv1.ListDraftsResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/drafts [get]
func (c *Controller) ListDrafts(ctx *core.Context) { query(c, ctx, c.service.listDrafts) }

// @Summary Create a draft
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.CreateDraftRequest true "Request body"
// @Success 201 {object} promptv1.DraftResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/drafts [post]
func (c *Controller) CreateDraft(ctx *core.Context) { body(c, ctx, 201, true, c.service.createDraft) }

// @Summary Get a draft and its source
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param draftID path string true "Draft ID"
// @Success 200 {object} promptv1.DraftResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/drafts/{draftID} [get]
func (c *Controller) GetDraft(ctx *core.Context) { query(c, ctx, c.service.getDraft) }

// @Summary Replace a draft if its revision matches
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param draftID path string true "Draft ID"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.UpdateDraftRequest true "Request body"
// @Success 200 {object} promptv1.DraftResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/drafts/{draftID} [put]
func (c *Controller) UpdateDraft(ctx *core.Context) { bodyPath(c, ctx, true, c.service.updateDraft) }

// @Summary Delete a draft if its revision matches
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param draftID path string true "Draft ID"
// @Param expectedRevision query integer true "Expected draft revision" minimum(1)
// @Success 204 "Draft deleted"
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/drafts/{draftID} [delete]
func (c *Controller) DeleteDraft(ctx *core.Context) {
	serve(c, ctx, 204, false, bindQuery[promptv1.DeleteDraftRequest], c.service.deleteDraft)
}

// @Summary Publish an immutable version
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.PublishVersionRequest true "Request body"
// @Success 201 {object} promptv1.PublishVersionResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/versions [post]
func (c *Controller) PublishVersion(ctx *core.Context) {
	body(c, ctx, 201, true, c.service.publishVersion)
}

// @Summary List published versions
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param limit query integer false "Page size" default(20) minimum(1) maximum(100)
// @Param cursor query string false "Cursor from a previous page"
// @Success 200 {object} promptv1.ListVersionsResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/versions [get]
func (c *Controller) ListVersions(ctx *core.Context) { query(c, ctx, c.service.listVersions) }

// @Summary Get a published version
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param number path integer true "Positive version number" minimum(1)
// @Success 200 {object} promptv1.ProjectVersion
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/versions/{number} [get]
func (c *Controller) GetVersion(ctx *core.Context) { query(c, ctx, c.service.getVersion) }

// @Summary Find prompt versions that use a snippet
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Success 200 {object} promptv1.DependentsResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/dependents [get]
func (c *Controller) ListDependents(ctx *core.Context) { unbound(c, ctx, false, c.service.dependents) }

// @Summary Render a draft or published prompt for debugging
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param request body promptv1.RenderRequest true "Request body"
// @Success 200 {object} promptv1.RenderResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/render [post]
func (c *Controller) Render(ctx *core.Context) { body(c, ctx, 200, false, c.service.render) }

// @Summary Resolve a published prompt by version number or alias
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param request body promptv1.VersionSelector true "Request body"
// @Success 200 {object} promptv1.ProjectVersion
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/resolve [post]
func (c *Controller) Resolve(ctx *core.Context) { body(c, ctx, 200, false, c.service.resolve) }

// @Summary Resolve a published prompt from query parameters
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param alias query string false "One of alias or version is required" Enums(staging,preview,production)
// @Param version query integer false "One of version or alias is required" minimum(1)
// @Success 200 {object} promptv1.ProjectVersion
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/resolve [get]
func (c *Controller) ResolveByQuery(ctx *core.Context) { query(c, ctx, c.service.resolveQuery) }

// @Summary List release aliases
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Success 200 {object} promptv1.ListAliasesResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/aliases [get]
func (c *Controller) ListAliases(ctx *core.Context) { unbound(c, ctx, false, c.service.listAliases) }

// @Summary Check whether a version is compatible with the alias target
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param alias path string true "Release alias" Enums(staging,preview,production)
// @Param request body promptv1.CompatibilityRequest true "Request body"
// @Success 200 {object} promptv1.CompatibilityResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/aliases/{alias}/compatibility [post]
func (c *Controller) CheckCompatibility(ctx *core.Context) {
	bodyPath(c, ctx, false, c.service.previewCompatibility)
}

// @Summary Promote a version to an alias
// @Description When prodRequireEval is enabled, production requires a passed run for the target version. Missing or invalid evidence returns 409 EvalGateFailed unless a manager forces promotion with a reason.
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param alias path string true "Release alias" Enums(staging,preview,production)
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.ReleaseRequest true "Request body"
// @Success 200 {object} promptv1.ReleaseAudit
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} promptv1.CompatibilityErrorResponse "Only SchemaIncompatible includes compatibility details"
// @Router /v1/prompts/{id}/aliases/{alias}/promote [post]
func (c *Controller) Promote(ctx *core.Context) { bodyPath(c, ctx, true, c.service.promote) }

// @Summary Roll an alias back to a version
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param alias path string true "Release alias" Enums(staging,preview,production)
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.RollbackRequest true "Request body"
// @Success 200 {object} promptv1.ReleaseAudit
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} promptv1.CompatibilityErrorResponse "Only SchemaIncompatible includes compatibility details"
// @Router /v1/prompts/{id}/aliases/{alias}/rollback [post]
func (c *Controller) Rollback(ctx *core.Context) { bodyPath(c, ctx, true, c.service.rollback) }

// @Summary List the release audit history
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param limit query integer false "Page size" default(20) minimum(1) maximum(100)
// @Param cursor query string false "Cursor from a previous page"
// @Param alias query string false "Release alias" Enums(staging,preview,production)
// @Success 200 {object} promptv1.ListAuditsResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/audits [get]
func (c *Controller) ListAudits(ctx *core.Context) { query(c, ctx, c.service.listAudits) }

// @Summary Manually resolve an unknown release outcome
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param auditID path string true "Release audit ID"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.ResolveAuditRequest true "Request body"
// @Success 200 {object} promptv1.ReleaseAudit
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/audits/{auditID}/resolve [post]
func (c *Controller) ResolveAudit(ctx *core.Context) { bodyPath(c, ctx, true, c.service.resolveAudit) }

// Golden sets with a baseline can need 200 calls. At the default concurrency
// and timeout that permits 50 minutes of inference. Leave M1 deadlines intact.
func inferenceDeadline(ctx *core.Context) {
	_ = http.NewResponseController(ctx.Writer).SetWriteDeadline(time.Now().Add(time.Hour))
}

// @Summary Compare rendered prompts across models
// @Tags evaluations
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Optional project scope"
// @Description Missing LLM configuration or complete inference outage returns 503 LLMUnavailable. Partial errors are included in the response.
// @Param request body promptv1.PlaygroundRunRequest true "Request body"
// @Success 200 {object} promptv1.PlaygroundRunResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/playground/run [post]
func (c *Controller) RunPlayground(ctx *core.Context) {
	inferenceDeadline(ctx)
	body(c, ctx, 200, false, c.service.runPlayground)
}

// @Summary Evaluate a published prompt against a golden set
// @Tags evaluations
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Optional project scope"
// @Param id path string true "Asset ID"
// @Param number path integer true "Version number" minimum(1)
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Description Missing LLM configuration or complete inference outage returns 503 LLMUnavailable. Partial errors are included in the response.
// @Param request body promptv1.GoldenEvalRequest true "Request body"
// @Success 200 {object} promptv1.EvalRunResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/versions/{number}/evals/golden [post]
func (c *Controller) RunGoldenEval(ctx *core.Context) {
	inferenceDeadline(ctx)
	bodyPath(c, ctx, true, c.service.runGoldenEval)
}

// @Summary List evaluations for a published version
// @Tags evaluations
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Optional project scope"
// @Param id path string true "Asset ID"
// @Param number path integer true "Version number" minimum(1)
// @Param limit query integer false "Page size" default(20) minimum(1) maximum(100)
// @Param cursor query string false "Cursor from a previous page"
// @Success 200 {object} promptv1.ListVersionEvalsResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/versions/{number}/evals [get]
func (c *Controller) ListVersionEvals(ctx *core.Context) { query(c, ctx, c.service.listVersionEvals) }

// @Summary Read evaluation and case results
// @Tags evaluations
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Optional project scope"
// @Param id path string true "Asset ID"
// @Param evalID path string true "Evaluation run ID"
// @Success 200 {object} promptv1.EvalRunResponse
// @Failure 400,413 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,409,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/evals/{evalID} [get]
func (c *Controller) GetEvalRun(ctx *core.Context) { query(c, ctx, c.service.getEvalRun) }

// @Summary Change the caller's Agent canary for a text prompt
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope"
// @Param x-forge-project-id header string false "Project scope"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param id path string true "Prompt asset ID"
// @Param request body promptv1.AgentRolloutRequest true "Rollout update"
// @Success 200 {object} promptv1.AgentRolloutResponse
// @Failure 400,401,403,404,409,413,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/agent-rollout [post]
func (c *Controller) AgentRollout(ctx *core.Context) {
	body(
		c,
		ctx,
		200,
		true,
		func(r *request, in promptv1.AgentRolloutRequest) (*promptv1.AgentRolloutResponse, error) {
			auth := ctx.Request.Header.Values(constants.HeaderAuthorization)
			if len(auth) != 1 || !strings.HasPrefix(auth[0], "Bearer ") ||
				strings.TrimSpace(auth[0][len("Bearer "):]) == "" {
				return nil, invalid("Expected one Bearer Authorization header")
			}
			return c.service.agentRollout(r, auth[0], in)
		},
	)
}

// @Summary Compare run metrics by prompt version, Agent version and routing bucket
// @Tags prompts
// @Security BearerAuth
// @Param x-forge-tenant-id header string true "Tenant scope"
// @Param x-forge-project-id header string false "Project scope"
// @Param id path string true "Prompt asset ID"
// @Param agentID query string false "Agent ID"
// @Param since query string false "Inclusive RFC3339 start, defaults to seven days before until"
// @Param until query string false "Exclusive RFC3339 end, defaults to now"
// @Success 200 {object} promptv1.PromptMetricsResponse
// @Failure 400,401,403,404,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/metrics [get]
func (c *Controller) GetPromptMetrics(ctx *core.Context) {
	query(c, ctx, c.service.getPromptMetrics)
}
