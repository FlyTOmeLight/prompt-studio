package prompt

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/constants"
	serrors "github.com/FlyTOmeLight/server-go/errors"
	servermiddleware "github.com/FlyTOmeLight/server-go/middleware"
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
// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Bearer token accepted by Forge Tenant.
type Controller struct {
	service *Service
}

// NewController builds the HTTP entry points with the service's tenant authorizer.
func NewController(service *Service) *Controller {
	return &Controller{service: service}
}

// RegisterRoutes registers prompt routes and their required Forge permissions.
func (c *Controller) RegisterRoutes(parent *core.RouterGroup) {
	group := parent.Group("/v1/prompts")
	emptyScope := func(*http.Request) (tenantv1.Scope, error) { return tenantv1.Scope{}, nil }
	authorize := func(action tenantv1.AccessAction) core.HandlerFunc {
		projectAuth := tenantv1.MiddlewareAuthorization(tenantv1.AuthorizationConfig{
			Client: c.service.tenant, Scope: emptyScope, RequireTenant: true, Action: action,
		})
		tenantAuth := tenantv1.MiddlewareAuthorization(tenantv1.AuthorizationConfig{
			Client: c.service.tenant, Scope: emptyScope, RequireTenant: true, TenantAction: action,
		})
		return func(ctx *core.Context) {
			if len(ctx.Request.Header.Values(constants.HeaderProjectID)) > 0 {
				projectAuth(ctx)
				return
			}
			tenantAuth(ctx)
		}
	}
	read, write, manage := authorize(
		tenantv1.AccessRead,
	), authorize(
		tenantv1.AccessWrite,
	), authorize(
		tenantv1.AccessManage,
	)
	group.POST("", write, c.CreateAsset)
	group.GET("", read, c.ListAssets)
	group.GET("/:id", read, c.GetAsset)
	group.PATCH("/:id", write, c.UpdateAsset)
	group.POST("/:id/archive", manage, c.ArchiveAsset)
	group.GET("/:id/drafts", read, c.ListDrafts)
	group.POST("/:id/drafts", write, c.CreateDraft)
	group.GET("/:id/drafts/:draftID", read, c.GetDraft)
	group.PUT("/:id/drafts/:draftID", write, c.UpdateDraft)
	group.DELETE("/:id/drafts/:draftID", write, c.DeleteDraft)
	group.POST("/:id/versions", write, c.PublishVersion)
	group.GET("/:id/versions", read, c.ListVersions)
	group.GET("/:id/versions/:number", read, c.GetVersion)
	group.GET("/:id/dependents", read, c.ListDependents)
	group.POST("/:id/render", read, c.Render)
	group.POST("/:id/resolve", read, c.Resolve)
	group.GET("/:id/resolve", read, c.ResolveByQuery)
	group.GET("/:id/aliases", read, c.ListAliases)
	group.POST("/:id/aliases/:alias/compatibility", read, c.CheckCompatibility)
	group.POST("/:id/aliases/:alias/"+string(promptv1.ReleaseActionPromote), write, c.Promote)
	group.POST("/:id/aliases/:alias/"+string(promptv1.ReleaseActionRollback), write, c.Rollback)
	group.GET("/:id/audits", read, c.ListAudits)
	group.POST("/:id/audits/:auditID/resolve", manage, c.ResolveAudit)
}

func begin(c *Controller, ctx *core.Context, idempotent bool) (*request, error) {
	var key string
	if idempotent {
		var err error
		key, err = idempotencyKey(ctx)
		if err != nil {
			return nil, err
		}
	}
	requestID := ctx.GetString(constants.KeyRequestID)
	if requestID == "" {
		requestID = servermiddleware.GetRequestID(ctx)
	}
	return c.service.newRequest(
		ctx.Request.Context(),
		ctx.Param("id"),
		requestID,
		ctx.Request.URL.Path,
		key,
	)
}

func respond[T any](ctx *core.Context, status int, out T, err error) {
	if err != nil {
		abortError(ctx, err)
		return
	}
	if status == http.StatusNoContent {
		ctx.Status(status)
		return
	}
	ctx.JSON(status, out)
}

func serve[O any](c *Controller, ctx *core.Context, status int, idempotent bool, run func(*request) (O, error)) {
	r, err := begin(c, ctx, idempotent)
	if err != nil {
		abortError(ctx, err)
		return
	}
	out, err := run(r)
	respond(ctx, status, out, err)
}

// jsonBody keeps numbers in free-form template values exact and preserves the
// JSON accepted by the M1 API. The framework binder still reads one bounded body.
type jsonBody[T any] struct {
	value     T
	present   bool
	decodeErr error
}

func (b *jsonBody[T]) UnmarshalJSON(data []byte) error {
	b.present = true
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	b.decodeErr = decoder.Decode(&b.value)
	return b.decodeErr
}

var bodyValidator = func() *validator.Validate {
	v := validator.New()
	v.SetTagName("binding")
	return v
}()

func bindBody[T any](ctx *core.Context) (T, error) {
	var body jsonBody[T]
	if err := defaults.Set(&body.value); err != nil {
		return body.value, err
	}
	if err := binder.Bind(ctx, &body).All().Error(); err != nil {
		var spec *promptspec.Error
		switch {
		case errors.As(body.decodeErr, &spec):
			return body.value, body.decodeErr
		case serrors.IsStatusCode(err, http.StatusRequestEntityTooLarge):
			return body.value, err
		case body.present && body.decodeErr == nil:
			return body.value, invalid("Request body must contain one JSON object")
		default:
			return body.value, invalid("Invalid JSON request body")
		}
	}
	if !body.present {
		return body.value, invalid("Invalid JSON request body")
	}
	if err := bodyValidator.Struct(&body.value); err != nil {
		return body.value, serrors.NewInvalidParameter(err.Error())
	}
	return body.value, nil
}

func serveBody[T, O any](
	c *Controller,
	ctx *core.Context,
	status int,
	idempotent bool,
	run func(*request, T) (O, error),
) {
	serve(c, ctx, status, idempotent, func(r *request) (O, error) {
		req, err := bindBody[T](ctx)
		if err != nil {
			var zero O
			return zero, err
		}
		return run(r, req)
	})
}

func serveQuery[T, O any](c *Controller, ctx *core.Context, status int, run func(*request, T) (O, error)) {
	serve(c, ctx, status, false, func(r *request) (O, error) {
		var req T
		var zero O
		if err := defaults.Set(&req); err != nil {
			return zero, err
		}
		// All validates the combined URI and query fields once. Expose only those sources.
		queryContext := &core.Context{Request: &http.Request{URL: ctx.Request.URL}, Params: ctx.Params}
		if err := binder.Bind(queryContext, &req).All().Error(); err != nil {
			return zero, err
		}
		return run(r, req)
	})
}

// CreateAsset creates a prompt or snippet asset.
// @Summary Create a prompt or snippet asset
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.CreateAssetRequest true "Request body"
// @Success 201 {object} promptv1.AssetResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} apierr.Error
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts [post]
func (c *Controller) CreateAsset(ctx *core.Context) {
	serveBody(c, ctx, http.StatusCreated, true, c.service.createAsset)
}

// ListAssets lists assets in the selected scope.
// @Summary List assets in the selected scope
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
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
func (c *Controller) ListAssets(ctx *core.Context) {
	serveQuery(c, ctx, http.StatusOK, c.service.listAssets)
}

// GetAsset gets an asset.
// @Summary Get an asset
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Success 200 {object} promptv1.AssetResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id} [get]
func (c *Controller) GetAsset(ctx *core.Context) {
	serve(c, ctx, http.StatusOK, false, c.service.getAsset)
}

// UpdateAsset updates asset metadata.
// @Summary Update asset metadata
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param request body promptv1.UpdateAssetRequest true "Request body"
// @Success 200 {object} promptv1.AssetResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} apierr.Error
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts/{id} [patch]
func (c *Controller) UpdateAsset(ctx *core.Context) {
	serveBody(c, ctx, http.StatusOK, false, c.service.updateAsset)
}

// ArchiveAsset archives an asset.
// @Summary Archive an asset
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Success 200 {object} promptv1.AssetResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} apierr.Error
// @Router /v1/prompts/{id}/archive [post]
func (c *Controller) ArchiveAsset(ctx *core.Context) {
	serve(c, ctx, http.StatusOK, true, c.service.archiveAsset)
}

// ListDrafts lists drafts of an asset.
// @Summary List drafts of an asset
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param limit query integer false "Page size, capped at 20 by the service" default(20) minimum(1) maximum(100)
// @Param cursor query string false "Cursor from a previous page"
// @Success 200 {object} promptv1.ListDraftsResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/drafts [get]
func (c *Controller) ListDrafts(ctx *core.Context) {
	serveQuery(c, ctx, http.StatusOK, c.service.listDrafts)
}

// CreateDraft creates a draft.
// @Summary Create a draft
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.CreateDraftRequest true "Request body"
// @Success 201 {object} promptv1.DraftResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} apierr.Error
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts/{id}/drafts [post]
func (c *Controller) CreateDraft(ctx *core.Context) {
	serveBody(c, ctx, http.StatusCreated, true, c.service.createDraft)
}

// GetDraft gets a draft and its source.
// @Summary Get a draft and its source
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param draftID path string true "Draft ID"
// @Success 200 {object} promptv1.DraftResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/drafts/{draftID} [get]
func (c *Controller) GetDraft(ctx *core.Context) {
	serveQuery(c, ctx, http.StatusOK, c.service.getDraft)
}

// UpdateDraft replaces a draft if its revision matches.
// @Summary Replace a draft if its revision matches
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param draftID path string true "Draft ID"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.UpdateDraftRequest true "Request body"
// @Success 200 {object} promptv1.DraftResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} apierr.Error
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts/{id}/drafts/{draftID} [put]
func (c *Controller) UpdateDraft(ctx *core.Context) {
	serveBody(
		c,
		ctx,
		http.StatusOK,
		true,
		func(r *request, req promptv1.UpdateDraftRequest) (*promptv1.DraftResponse, error) {
			var path promptv1.DraftPath
			if err := binder.Bind(ctx, &path).Uri().Error(); err != nil {
				return nil, err
			}
			return c.service.updateDraft(r, path.DraftID, req)
		},
	)
}

// DeleteDraft deletes a draft if its revision matches.
// @Summary Delete a draft if its revision matches
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param draftID path string true "Draft ID"
// @Param expectedRevision query integer true "Expected draft revision" minimum(1)
// @Success 204 "Draft deleted"
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} apierr.Error
// @Router /v1/prompts/{id}/drafts/{draftID} [delete]
func (c *Controller) DeleteDraft(ctx *core.Context) {
	serveQuery(c, ctx, http.StatusNoContent, func(r *request, req promptv1.DeleteDraftRequest) (struct{}, error) {
		return struct{}{}, c.service.deleteDraft(r, req)
	})
}

// PublishVersion publishes an immutable version.
// @Summary Publish an immutable version
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.PublishVersionRequest true "Request body"
// @Success 201 {object} promptv1.PublishVersionResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} apierr.Error
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts/{id}/versions [post]
func (c *Controller) PublishVersion(ctx *core.Context) {
	serveBody(c, ctx, http.StatusCreated, true, c.service.publishVersion)
}

// ListVersions lists published versions.
// @Summary List published versions
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param limit query integer false "Page size" default(20) minimum(1) maximum(100)
// @Param cursor query string false "Cursor from a previous page"
// @Success 200 {object} promptv1.ListVersionsResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/versions [get]
func (c *Controller) ListVersions(ctx *core.Context) {
	serveQuery(c, ctx, http.StatusOK, c.service.listVersions)
}

// GetVersion gets a published version.
// @Summary Get a published version
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param number path integer true "Positive version number" minimum(1)
// @Success 200 {object} promptv1.ProjectVersion
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/versions/{number} [get]
func (c *Controller) GetVersion(ctx *core.Context) {
	serveQuery(c, ctx, http.StatusOK, c.service.getVersion)
}

// ListDependents finds prompt versions that use a snippet.
// @Summary Find prompt versions that use a snippet
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Success 200 {object} promptv1.DependentsResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/dependents [get]
func (c *Controller) ListDependents(ctx *core.Context) {
	serve(c, ctx, http.StatusOK, false, c.service.dependents)
}

// Render renders a draft or published prompt for debugging.
// @Summary Render a draft or published prompt for debugging
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param request body promptv1.RenderRequest true "Request body"
// @Success 200 {object} promptv1.RenderResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} apierr.Error
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts/{id}/render [post]
func (c *Controller) Render(ctx *core.Context) {
	serveBody(c, ctx, http.StatusOK, false, c.service.render)
}

// Resolve resolves a published prompt by version number or alias.
// @Summary Resolve a published prompt by version number or alias
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param request body promptv1.VersionSelector true "Request body"
// @Success 200 {object} promptv1.ProjectVersion
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts/{id}/resolve [post]
func (c *Controller) Resolve(ctx *core.Context) {
	serveBody(c, ctx, http.StatusOK, false, c.service.resolve)
}

// ResolveByQuery resolves a published prompt from query parameters.
// @Summary Resolve a published prompt from query parameters
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param alias query string false "One of alias or version is required" Enums(staging,preview,production)
// @Param version query integer false "One of version or alias is required" minimum(1)
// @Success 200 {object} promptv1.ProjectVersion
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/resolve [get]
func (c *Controller) ResolveByQuery(ctx *core.Context) {
	serveQuery(
		c,
		ctx,
		http.StatusOK,
		func(r *request, req promptv1.ResolveQuery) (*promptv1.ProjectVersion, error) {
			var input promptv1.VersionSelector
			if len(req.Aliases) > 1 || len(req.Versions) > 1 {
				return nil, invalid("Provide exactly one version number or alias")
			}
			if len(req.Aliases) == 1 {
				input.Alias = &req.Aliases[0]
			}
			if len(req.Versions) == 1 {
				number, err := positive(req.Versions[0])
				if err != nil {
					return nil, err
				}
				input.VersionNumber = &number
			}
			return c.service.resolve(r, input)
		},
	)
}

// ListAliases lists release aliases.
// @Summary List release aliases
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Success 200 {object} promptv1.ListAliasesResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Router /v1/prompts/{id}/aliases [get]
func (c *Controller) ListAliases(ctx *core.Context) {
	serve(c, ctx, http.StatusOK, false, c.service.listAliases)
}

// CheckCompatibility checks whether a version is compatible with the alias target.
// @Summary Check whether a version is compatible with the alias target
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param alias path string true "Release alias" Enums(staging,preview,production)
// @Param request body promptv1.CompatibilityRequest true "Request body"
// @Success 200 {object} promptv1.CompatibilityResponse
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} apierr.Error
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts/{id}/aliases/{alias}/compatibility [post]
func (c *Controller) CheckCompatibility(ctx *core.Context) {
	serveBody(
		c,
		ctx,
		http.StatusOK,
		false,
		func(r *request, req promptv1.CompatibilityRequest) (*promptv1.CompatibilityResponse, error) {
			var path promptv1.AliasPath
			if err := binder.Bind(ctx, &path).Uri().Error(); err != nil {
				return nil, err
			}
			return c.service.previewCompatibility(r, path.Alias, req)
		},
	)
}

// Promote promotes a version to an alias.
// @Summary Promote a version to an alias
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param alias path string true "Release alias" Enums(staging,preview,production)
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.ReleaseRequest true "Request body"
// @Success 200 {object} promptv1.ReleaseAudit
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} promptv1.CompatibilityErrorResponse "Only SchemaIncompatible includes compatibility details"
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts/{id}/aliases/{alias}/promote [post]
func (c *Controller) Promote(ctx *core.Context) {
	serveBody(
		c,
		ctx,
		http.StatusOK,
		true,
		func(r *request, req promptv1.ReleaseRequest) (*promptv1.ReleaseAudit, error) {
			var path promptv1.AliasPath
			if err := binder.Bind(ctx, &path).Uri().Error(); err != nil {
				return nil, err
			}
			return c.service.release(r, path.Alias, promptv1.ReleaseActionPromote, req)
		},
	)
}

// Rollback rolls an alias back to a version.
// @Summary Roll an alias back to a version
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param alias path string true "Release alias" Enums(staging,preview,production)
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.RollbackRequest true "Request body"
// @Success 200 {object} promptv1.ReleaseAudit
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} promptv1.CompatibilityErrorResponse "Only SchemaIncompatible includes compatibility details"
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts/{id}/aliases/{alias}/rollback [post]
func (c *Controller) Rollback(ctx *core.Context) {
	serveBody(
		c,
		ctx,
		http.StatusOK,
		true,
		func(r *request, req promptv1.RollbackRequest) (*promptv1.ReleaseAudit, error) {
			var path promptv1.AliasPath
			if err := binder.Bind(ctx, &path).Uri().Error(); err != nil {
				return nil, err
			}
			return c.service.release(
				r,
				path.Alias,
				promptv1.ReleaseActionRollback,
				promptv1.ReleaseRequest(req),
			)
		},
	)
}

// ListAudits lists the release audit history.
// @Summary List the release audit history
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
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
func (c *Controller) ListAudits(ctx *core.Context) {
	serveQuery(c, ctx, http.StatusOK, c.service.listAudits)
}

// ResolveAudit manually resolves an unknown release outcome.
// @Summary Manually resolve an unknown release outcome
// @Tags prompts
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param x-forge-tenant-id header string true "Tenant scope selection"
// @Param x-forge-project-id header string false "Project scope selection; omit for tenant-scoped assets"
// @Param id path string true "Prompt Studio asset ID"
// @Param auditID path string true "Release audit ID"
// @Param Idempotency-Key header string true "Idempotency key" minlength(1) maxlength(64)
// @Param request body promptv1.ResolveAuditRequest true "Request body"
// @Success 200 {object} promptv1.ReleaseAudit
// @Failure 400 {object} promptv1.ValidationErrorResponse
// @Failure 401,403,404,422,500,503 {object} apierr.Error
// @Failure 409 {object} apierr.Error
// @Failure 413 {object} promptv1.ValidationErrorResponse
// @Router /v1/prompts/{id}/audits/{auditID}/resolve [post]
func (c *Controller) ResolveAudit(ctx *core.Context) {
	serveBody(
		c,
		ctx,
		http.StatusOK,
		true,
		func(r *request, req promptv1.ResolveAuditRequest) (*promptv1.ReleaseAudit, error) {
			var path promptv1.AuditPath
			if err := binder.Bind(ctx, &path).Uri().Error(); err != nil {
				return nil, err
			}
			return c.service.resolveAudit(r, path.AuditID, req)
		},
	)
}
