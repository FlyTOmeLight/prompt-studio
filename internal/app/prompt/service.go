package prompt

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	av1 "github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/apierr"
	"github.com/FlyTOmeLight/server-go/constants"
	"github.com/FlyTOmeLight/server-go/cron"
	serrors "github.com/FlyTOmeLight/server-go/errors"
	"github.com/FlyTOmeLight/server-go/logger"
	servermiddleware "github.com/FlyTOmeLight/server-go/middleware"
	core "github.com/FlyTOmeLight/server-go/pkg"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	pv1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

// Service implements tenant- and project-scoped prompt operations.
type Service struct {
	agentic  *client.Agentic
	db       *gorm.DB
	tenant   *tenantv1.Client
	artifact *client.Artifact
	llm      *client.LLMClient
}

// NewService builds the prompt operations with their database and peer clients.
func NewService(
	db *gorm.DB,
	tenant *tenantv1.Client,
	artifact *client.Artifact,
	llm *client.LLMClient,
	agentic *client.Agentic,
) *Service {
	return &Service{db: db, tenant: tenant, artifact: artifact, llm: llm, agentic: agentic}
}

type request struct {
	ctx        context.Context
	identity   client.ArtifactIdentity
	asset      *table.PromptAsset
	requestKey string
}

type detailedError struct {
	*pv1.ErrorResponse
	details pv1.CompatibilityDetails
}

func (e *detailedError) Unwrap() error { return e.ErrorResponse }

func (s *Service) newRequest(ctx context.Context, assetID, reqID, path, key string) (*request, error) {
	auth, ok := tenantv1.AuthorizationFromContext(ctx)
	if !ok || auth.Principal == nil || auth.Principal.ID == "" || auth.TenantID == nil || *auth.TenantID == "" {
		return nil, failure(503, pv1.CodeIdentityUnavailable, "Verified scope unavailable")
	}
	r := &request{ctx: ctx, identity: client.ArtifactIdentity{
		TenantID: *auth.TenantID, ActorID: auth.Principal.ID, RequestID: reqID,
	}}
	if auth.ProjectID != nil {
		r.identity.ProjectID = *auth.ProjectID
	}
	if key != "" {
		scope := "/v1/tenants/" + url.PathEscape(r.identity.TenantID)
		if r.identity.ProjectID != "" {
			scope += "/projects/" + url.PathEscape(r.identity.ProjectID)
		}
		var in []byte
		for _, v := range []string{r.identity.ActorID, scope + strings.TrimPrefix(path, "/v1"), key} {
			in = append(binary.AppendUvarint(in, uint64(len(v))), v...)
		}
		sum := sha256.Sum256(in)
		r.requestKey = hex.EncodeToString(sum[:])
	}
	if assetID == "" {
		return r, nil
	}
	id, err := uuid.Parse(assetID)
	if err != nil {
		return nil, notFound("Asset")
	}
	r.asset, err = r.loadAsset(s.db, id)
	return r, err
}

func (s *Service) artCtx(r *request) context.Context {
	return s.artifact.WithIdentity(r.ctx, r.identity)
}

func (r *request) loadAsset(db *gorm.DB, id uuid.UUID) (*table.PromptAsset, error) {
	return table.GetPromptAsset(r.ctx, db, r.identity.TenantID, projectPtr(r.identity.ProjectID), id)
}

func (r *request) assetScope(db *gorm.DB) *gorm.DB {
	return table.ScopePromptAssets(db.WithContext(r.ctx), r.identity.TenantID, projectPtr(r.identity.ProjectID))
}

func projectPtr(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

func sameProject(p *string, want string) bool {
	return (want == "" && p == nil) || (p != nil && want != "" && *p == want)
}

func (r *request) path() av1.ArtifactPath { return av1.ArtifactPath{ArtifactID: r.asset.ArtifactID} }

func (r *request) writable() error {
	if r.asset.ArchivedAt != nil {
		return conflict(pv1.CodeArtifactArchived, "Asset is archived")
	}
	return nil
}

func (s *Service) canReadScope(r *request, proj string) (bool, error) {
	res, err := s.tenant.CheckAccess(r.ctx, &tenantv1.CheckAccessRequest{
		TenantID: r.identity.TenantID, ProjectID: proj, UserID: r.identity.ActorID, Action: tenantv1.AccessRead,
	})
	if err != nil || (res.Allowed && (res.TenantID != r.identity.TenantID || res.ProjectID != proj)) {
		return false, failure(503, pv1.CodeIdentityUnavailable, "Scope read permission check unavailable")
	}
	return res.Allowed, nil
}

func (s *Service) requireManage(r *request) error {
	res, err := s.tenant.CheckAccess(r.ctx, &tenantv1.CheckAccessRequest{
		TenantID: r.identity.TenantID, ProjectID: r.identity.ProjectID,
		UserID: r.identity.ActorID, Action: tenantv1.AccessManage,
	})
	switch {
	case err != nil:
		if a, ok := errors.AsType[*tenantv1.Error](err); ok && a.Status < 500 {
			return failure(a.Status, a.Code, a.Message)
		}
		return failure(503, pv1.CodeIdentityUnavailable, "Scope permission check unavailable")
	case !res.Allowed:
		return failure(403, pv1.CodeForbiddenManageRequired, "Manage permission required in the selected scope")
	case res.TenantID != r.identity.TenantID || res.ProjectID != r.identity.ProjectID:
		return failure(503, pv1.CodeIdentityUnavailable, "Verified scope unavailable")
	default:
		return nil
	}
}

func positive(raw string) (int64, error) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 || strings.HasPrefix(raw, "+") {
		return 0, invalid("Expected a positive integer")
	}
	return n, nil
}

func pageRows[T any](q *gorm.DB, limit int) ([]T, bool, error) {
	var rows []T
	err := q.Limit(limit + 1).Find(&rows).Error
	return rows[:min(len(rows), limit)], len(rows) > limit, err
}

func requestID(c *core.Context) string {
	if id := c.GetString(constants.KeyRequestID); id != "" {
		return id
	}
	return servermiddleware.GetRequestID(c)
}

func failure(status int, code, msg string) *pv1.ErrorResponse {
	return &pv1.ErrorResponse{Status: status, Code: code, Message: msg}
}

func conflict(code, msg string) *pv1.ErrorResponse { return failure(409, code, msg) }

func invalid(msg string) *pv1.ErrorResponse { return failure(400, pv1.CodeInvalidParameter, msg) }

func notFound(res string) *pv1.ErrorResponse {
	return failure(404, pv1.CodeResourceNotFound, res+" not found")
}

func artUnavailable(msg string) *pv1.ErrorResponse {
	return failure(503, pv1.CodeArtifactStoreUnavailable, msg)
}

func keyMismatch(op string) *pv1.ErrorResponse {
	return conflict(pv1.CodeIdempotentParameterMismatch, pv1.HeaderIdempotencyKey+" was used for "+op)
}

func abortError(c *core.Context, err error) {
	requestID(c)
	detailed := func(e error) pv1.ErrorResponse {
		_ = c.Error(e)
		w := apierr.Normalize(e, c.GetBool("server.Debug"))
		w.RequestID = c.GetString(constants.KeyRequestID)
		w.SetStatusCode(c.GetInt("server.AppCode"))
		return *w
	}
	if d, ok := errors.AsType[*detailedError](err); ok {
		w := detailed(d.ErrorResponse)
		c.AbortWithStatusJSON(w.Status, pv1.CompatibilityErrorResponse{Error: w, Details: d.details})
		return
	}
	if sp, ok := errors.AsType[*promptspec.Error](err); ok {
		st := map[bool]int{true: 413, false: 400}[string(sp.Code) == pv1.CodePayloadTooLarge]
		api := failure(st, string(sp.Code), sp.Message)
		if sp.Path != "" {
			w, d := detailed(api), &pv1.ValidationDetails{Field: sp.Path}
			c.AbortWithStatusJSON(w.Status, pv1.ValidationErrorResponse{Error: w, Details: d})
			return
		}
		err = api
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = serrors.ErrorResourceNotFound
	} else if _, ok := errors.AsType[*pv1.ErrorResponse](err); !ok {
		logger.Errorf(c, "Prompt Studio operation failed: %v", err)
		err = serrors.ErrorInternalError
	}
	serrors.AbortWithError(c, err)
}

// artifactError maps errors at the Artifact SDK call site, where their origin is known.
func artifactError(err error) *pv1.ErrorResponse {
	if up, ok := errors.AsType[*av1.ErrorResponse](err); ok {
		return artifactFailure(up.Status, up.Code, up.Message)
	}
	return artUnavailable("Artifact Store unavailable")
}

func artifactFailure(status int, code, msg string) *pv1.ErrorResponse {
	switch status {
	case 400:
		return invalid("Artifact Store rejected the request")
	case 403:
		return failure(403, pv1.CodeAccessDenied, "Artifact Store denied access")
	case 404, 410:
		return notFound("Artifact Store resource")
	case 409:
		switch code {
		case av1.CodeIdempotentParameterMismatch, "IdempotencyKeyConflict":
			return serrors.New(serrors.WithMessage(serrors.ErrorIdempotentParameterMismatch, msg))
		case pv1.CodeResourceAlreadyExists, "AssetNameConflict", av1.CodeArtifactNameConflict:
			return conflict(pv1.CodeResourceAlreadyExists, msg)
		case av1.CodeArtifactArchived:
			return conflict(pv1.CodeArtifactArchived, msg)
		default:
			return conflict(pv1.CodeRevisionConflict, msg)
		}
	case 413:
		return failure(413, pv1.CodePayloadTooLarge, "Artifact payload exceeds the limit")
	case 422:
		return failure(422, pv1.CodeUnprocessableEntity, "Artifact Store could not process the request")
	default:
		return artUnavailable("Artifact Store unavailable")
	}
}

func draftError(err error) *pv1.ErrorResponse {
	if api := artifactError(err); api.Code != pv1.CodeRevisionConflict {
		return api
	}
	return conflict(pv1.CodeRevisionConflict, "Draft revision changed")
}

func isMissing(err error) bool {
	up, ok := errors.AsType[*av1.ErrorResponse](err)
	return ok && (up.Status == 404 || up.Status == 410)
}

var assetName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func artifactType(kind pv1.AssetKind) string {
	if kind == pv1.AssetKindSnippet {
		return "prompt-snippet"
	}
	return string(pv1.AssetKindPrompt)
}

func artifactURI(a *table.PromptAsset) string {
	s := "artifact://" + url.PathEscape(a.TenantID)
	if a.ProjectID != nil {
		s += "/projects/" + url.PathEscape(*a.ProjectID)
	}
	return s + "/artifacts/" + artifactType(a.Kind) + "/" + url.PathEscape(a.ArtifactID)
}

func assetView(a *table.PromptAsset) pv1.AssetResponse {
	return pv1.AssetResponse{
		ID: a.ID, TenantID: a.TenantID, ProjectID: a.ProjectID, Kind: a.Kind, PromptType: a.PromptType,
		Name: a.Name, Description: a.Description, ArtifactID: a.ArtifactID, ArtifactURI: artifactURI(a),
		LatestVersion: a.LatestVersion, ProdRequireAdmin: a.ProdRequireAdmin,
		ProdRequireEval: a.ProdRequireEval, Labels: a.LabelsJSON,
		ArchivedAt: a.ArchivedAt, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
	}
}

func digest(v any) (string, error) {
	sum, err := promptspec.SHA256Digest(v)
	if err != nil {
		return "", invalid("Request cannot be encoded as canonical JSON")
	}
	return strings.TrimPrefix(sum, "sha256:"), nil
}

func matchesArtifact(a *av1.ArtifactResponse, kind pv1.AssetKind, tenant, proj string) bool {
	return a.TenantID == tenant && sameProject(a.ProjectID, proj) && a.UserID == nil &&
		a.Type == artifactType(kind)
}

func assetDBError(err error) error {
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok &&
		(pg.ConstraintName == "uk_prompt_assets_project_name" || pg.ConstraintName == "uk_prompt_assets_tenant_name") {
		return conflict(pv1.CodeResourceAlreadyExists, "Asset name already exists")
	}
	return err
}

func (s *Service) createAsset(r *request, in pv1.CreateAssetRequest) (*pv1.AssetResponse, error) {
	var ptype *promptspec.PromptType
	switch {
	case !assetName.MatchString(in.Name):
		return nil, invalid("Invalid asset name or description")
	case in.Kind == pv1.AssetKindPrompt:
		var v promptspec.PromptType
		if json.Unmarshal(in.PromptType, &v) != nil || (v != promptspec.TypeText && v != promptspec.TypeChat) {
			return nil, invalid("promptType must be text or chat")
		}
		ptype = &v
	case in.Kind == pv1.AssetKindSnippet:
		if in.PromptType != nil {
			return nil, invalid("snippet cannot specify promptType")
		}
	default:
		return nil, invalid("kind must be prompt or snippet")
	}
	requireEval := in.ProdRequireEval != nil && *in.ProdRequireEval
	if in.ProdRequireEval != nil && in.Kind == pv1.AssetKindSnippet {
		return nil, invalid("Snippets cannot specify prodRequireEval")
	}
	if in.ProdRequireAdmin || in.ProdRequireEval != nil {
		if err := s.requireManage(r); err != nil {
			return nil, err
		}
	}
	if in.Labels == nil {
		in.Labels = map[string]string{}
	}
	// Preserve historical snippet digest that included promptType: null.
	fp, err := digest(struct {
		pv1.CreateAssetRequest
		PromptType json.RawMessage `json:"promptType"`
	}{CreateAssetRequest: in, PromptType: in.PromptType})
	if err != nil {
		return nil, err
	}
	kd, bd := sha256.Sum256([]byte(r.requestKey)), sha256.Sum256([]byte(fp))
	var id uuid.UUID
	copy(id[:8], kd[:8])
	copy(id[8:], bd[:8])
	id[0] = (0xa+id[0]%6)<<4 | (id[0] & 0x0f)
	id[6], id[8] = (id[6]&0x0f)|0x80, (id[8]&0x3f)|0x80
	row := table.PromptAsset{
		ID: id, TenantID: r.identity.TenantID, ProjectID: projectPtr(r.identity.ProjectID),
		Kind: in.Kind, PromptType: ptype, Name: in.Name, Description: in.Description,
		ProdRequireEval: requireEval, ProdRequireAdmin: in.ProdRequireAdmin, LabelsJSON: in.Labels,
	}
	db := s.db.WithContext(r.ctx)
	if ex, err := existingCreate(db, &row); err != nil {
		return nil, err
	} else if ex != nil {
		return new(assetView(ex)), nil
	}
	remote, err := s.artifact.CreateArtifact(s.artCtx(r), &av1.CreateArtifactRequest{
		Name: id.String(), Type: artifactType(row.Kind), ProjectID: row.ProjectID,
		VersionScheme: av1.VersionSchemeInteger, RequestKey: r.requestKey,
	})
	if err != nil {
		return nil, artifactError(err)
	}
	if remote.ID == "" || remote.Name != id.String() ||
		!matchesArtifact(remote, row.Kind, row.TenantID, r.identity.ProjectID) {
		return nil, artUnavailable("Artifact Store returned an invalid asset")
	}
	row.ArtifactID = remote.ID
	err = assetDBError(db.Transaction(func(tx *gorm.DB) error {
		if err := lockName(tx, r, row.Kind, row.Name); err != nil {
			return err
		}
		ex, err := existingCreate(tx, &row)
		switch {
		case err != nil:
			return err
		case ex != nil:
			row = *ex
			return nil
		case remote.State == av1.ArtifactArchived:
			msg := "Asset creation superseded; use new " + pv1.HeaderIdempotencyKey
			return conflict(pv1.CodeResourceAlreadyExists, msg)
		case remote.State != av1.ArtifactActive:
			return artUnavailable("Artifact Store returned an invalid asset state")
		default:
			return tx.Create(&row).Error
		}
	}))
	if api, ok := err.(*pv1.ErrorResponse); ok && api.Code == pv1.CodeResourceAlreadyExists &&
		remote.State == av1.ArtifactActive {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
		defer cancel()
		req := &av1.ArchiveArtifactRequest{ArtifactPath: av1.ArtifactPath{ArtifactID: remote.ID}}
		if _, ce := s.artifact.ArchiveArtifact(s.artifact.WithIdentity(ctx, r.identity), req); ce != nil {
			logger.Errorf(ctx, "Archive unregistered artifact %s: %v", remote.ID, artifactError(ce))
		}
	}
	if err != nil {
		return nil, err
	}
	return new(assetView(&row)), nil
}

func existingCreate(db *gorm.DB, row *table.PromptAsset) (*table.PromptAsset, error) {
	var ex table.PromptAsset
	scope := table.ScopePromptAssets(db, row.TenantID, row.ProjectID)
	byID := clause.OrderBy{Expression: clause.Expr{SQL: "(id = ?) DESC", Vars: []any{row.ID}}}
	err := scope.Order(byID).
		Take(&ex, "(id = ? OR (kind = ? AND LOWER(name) = LOWER(?)))", row.ID, row.Kind, row.Name).
		Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	case ex.ID == row.ID:
		return &ex, nil
	case [8]byte(ex.ID[:8]) == [8]byte(row.ID[:8]):
		return nil, keyMismatch("different parameters")
	default:
		return nil, conflict(pv1.CodeResourceAlreadyExists, "Asset name already exists")
	}
}

func lockName(tx *gorm.DB, r *request, kind pv1.AssetKind, name string) error {
	fp, _ := digest([]string{r.identity.TenantID, r.identity.ProjectID, string(kind), strings.ToLower(name)})
	key, _ := strconv.ParseUint(fp[:16], 16, 64)
	return tx.Exec("SELECT pg_advisory_xact_lock(?)", int64(key)).Error
}

func (s *Service) listAssets(r *request, in pv1.ListAssetsRequest) (*pv1.ListAssetsResponse, error) {
	db := r.assetScope(s.db)
	if in.Kind != nil {
		if *in.Kind != pv1.AssetKindPrompt && *in.Kind != pv1.AssetKindSnippet {
			return nil, invalid("Invalid kind")
		}
		db = db.Where("kind = ?", *in.Kind)
	}
	if in.PromptType != nil {
		if *in.PromptType != promptspec.TypeText && *in.PromptType != promptspec.TypeChat {
			return nil, invalid("Invalid promptType")
		}
		db = db.Where("prompt_type = ?", *in.PromptType)
	}
	if q := in.Query; q != "" {
		q = "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(q) + "%"
		db = db.Where("(name ILIKE ? ESCAPE '!' OR description ILIKE ? ESCAPE '!')", q, q)
	}
	switch in.IncludeArchived {
	case "", "false":
		db = db.Where("archived_at IS NULL")
	case "true":
	default:
		return nil, invalid("includeArchived must be true or false")
	}
	if in.Cursor != "" {
		next, err := uuid.Parse(in.Cursor)
		if err != nil {
			return nil, invalid("Invalid cursor")
		}
		db = db.Where("id > ?", next)
	}
	rows, more, err := pageRows[table.PromptAsset](db.Order("id ASC"), in.Limit)
	if err != nil {
		return nil, err
	}
	out := pv1.ListAssetsResponse{Items: make([]pv1.AssetResponse, len(rows))}
	for i := range rows {
		out.Items[i] = assetView(&rows[i])
	}
	if more {
		out.NextCursor = rows[len(rows)-1].ID.String()
	}
	return &out, nil
}

func (s *Service) getAsset(r *request) (*pv1.AssetResponse, error) {
	return new(assetView(r.asset)), nil
}

func (s *Service) updateAsset(r *request, in pv1.UpdateAssetRequest) (*pv1.AssetResponse, error) {
	switch {
	case in.ProdRequireEval != nil && r.asset.Kind == pv1.AssetKindSnippet:
		return nil, invalid("Snippets cannot specify prodRequireEval")
	case in.Name != nil && !assetName.MatchString(*in.Name):
		return nil, invalid("Invalid asset name")
	case in.ProdRequireAdmin != nil || in.ProdRequireEval != nil:
		if err := s.requireManage(r); err != nil {
			return nil, err
		}
	}
	u := &table.PromptAsset{}
	var fields []string
	if in.Name != nil {
		u.Name, fields = *in.Name, append(fields, "Name")
	}
	if in.Description != nil {
		u.Description, fields = *in.Description, append(fields, "Description")
	}
	if in.Labels != nil {
		u.LabelsJSON, fields = *in.Labels, append(fields, "LabelsJSON")
	}
	if in.ProdRequireAdmin != nil {
		u.ProdRequireAdmin, fields = *in.ProdRequireAdmin, append(fields, "ProdRequireAdmin")
	}
	if in.ProdRequireEval != nil {
		u.ProdRequireEval = *in.ProdRequireEval
		fields = append(fields, "ProdRequireEval")
	}
	if len(fields) == 0 {
		return new(assetView(r.asset)), nil
	}
	if err := assetDBError(s.db.WithContext(r.ctx).Transaction(func(tx *gorm.DB) error {
		if in.Name != nil {
			if err := lockName(tx, r, r.asset.Kind, *in.Name); err != nil {
				return err
			}
		}
		return tx.Model(r.asset).Select(fields).Updates(u).Error
	})); err != nil {
		return nil, err
	}
	return new(assetView(r.asset)), nil
}

func tryArchiveLock(db *gorm.DB, query string, id uuid.UUID) (bool, error) {
	k1, k2 := int32(binary.BigEndian.Uint32(id[:4])), int32(binary.BigEndian.Uint32(id[4:8]))
	var ok bool
	err := db.Raw(query, k1, k2).Scan(&ok).Error
	return ok, err
}

func (s *Service) archiveAsset(r *request) (*pv1.AssetResponse, error) {
	if r.asset.ArchivedAt != nil {
		return new(assetView(r.asset)), nil
	}
	var row *table.PromptAsset
	if err := s.db.WithContext(r.ctx).Connection(func(conn *gorm.DB) error {
		conn, id := conn.Session(&gorm.Session{}), r.asset.ID
		dropConn := func() { _ = conn.Statement.ConnPool.(*sql.Conn).Raw(func(any) error { return driver.ErrBadConn }) }
		locked, err := tryArchiveLock(conn, "SELECT pg_try_advisory_lock(?, ?)", id)
		if err != nil {
			dropConn()
			return err
		}
		if !locked {
			return conflict(pv1.CodeReleaseOperationPending, "An asset operation is in progress")
		}
		defer func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 2*time.Second)
			defer cancel()
			const uq = "SELECT pg_advisory_unlock(?, ?)"
			if _, err := tryArchiveLock(conn.WithContext(ctx), uq, id); err != nil {
				dropConn()
			}
		}()
		if row, err = r.loadAsset(conn, id); err != nil || row.ArchivedAt != nil {
			return err
		}
		var pending bool
		const q = "SELECT EXISTS(SELECT 1 FROM prompt_release_audits WHERE asset_id = ? AND status = ?)"
		if err := conn.Raw(q, row.ID, pv1.ReleaseStatusPending).Scan(&pending).Error; err != nil {
			return err
		}
		if pending {
			return conflict(pv1.CodeReleaseOperationPending, "A release is pending")
		}
		req := &av1.ArchiveArtifactRequest{ArtifactPath: r.path()}
		remote, err := s.artifact.ArchiveArtifact(s.artCtx(r), req)
		if err != nil {
			return artifactError(err)
		}
		if remote.ID != row.ArtifactID || remote.State != av1.ArtifactArchived {
			return artUnavailable("Artifact Store did not confirm archival")
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
		defer cancel()
		at := cmp.Or(remote.UpdatedAt, time.Now().UTC())
		return conn.WithContext(ctx).Model(row).Update("archived_at", at).Error
	}); err != nil {
		return nil, err
	}
	return new(assetView(row)), nil
}

func (s *Service) aliasState(r *request, name pv1.ReleaseAlias) (*av1.AliasResponse, error) {
	req := &av1.GetAliasRequest{
		AliasPath: av1.AliasPath{ArtifactPath: r.path(), Name: string(name)}, IncludeDeleted: true,
	}
	a, err := s.artifact.GetAlias(s.artCtx(r), req)
	if _, miss := errors.AsType[*client.ErrAliasNotFound](err); miss {
		return &av1.AliasResponse{Name: string(name), ArtifactID: r.asset.ArtifactID}, nil
	}
	if err != nil {
		return nil, artifactError(err)
	}
	if a.ArtifactID != r.asset.ArtifactID || a.Name != string(name) || a.Revision < 1 ||
		(a.Target != nil && (a.Target.ArtifactID != r.asset.ArtifactID || a.Target.Sequence < 1 || a.Target.ID == "")) {
		return nil, artUnavailable("Artifact Store returned an invalid alias")
	}
	return a, nil
}

func (s *Service) listAliases(r *request) (*pv1.ListAliasesResponse, error) {
	if r.asset.Kind != pv1.AssetKindPrompt {
		return nil, invalid("Only prompt assets have aliases")
	}
	out := &pv1.ListAliasesResponse{}
	for _, name := range pv1.ReleaseAliases() {
		st, err := s.aliasState(r, name)
		if err != nil {
			return nil, err
		}
		item := pv1.Alias{Alias: name, Revision: st.Revision}
		if t := st.Target; t != nil {
			item.VersionNumber, item.VersionID, item.VersionURI = &t.Sequence, &t.ID, &t.VersionURI
		}
		out.Items = append(out.Items, item)
	}
	audits, err := s.latestSuccessfulReleases(r, []uuid.UUID{r.asset.ID})
	for i, it := range out.Items {
		out.Items[i].UpdatedAt = audits[r.asset.ID][it.Alias].ResolvedAt
	}
	return out, err
}

type successfulRelease struct {
	AssetID    uuid.UUID
	Alias      pv1.ReleaseAlias
	ToVersion  int64
	ResolvedAt *time.Time
}

func (s *Service) latestSuccessfulReleases(r *request, ids []uuid.UUID) (
	map[uuid.UUID]map[pv1.ReleaseAlias]successfulRelease, error,
) {
	out := make(map[uuid.UUID]map[pv1.ReleaseAlias]successfulRelease, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []successfulRelease
	const join = "JOIN prompt_assets AS asset ON asset.id = asset_id AND asset.tenant_id = prompt_release_audits.tenant_id AND COALESCE(asset.project_id, '') = prompt_release_audits.project_id"
	const ord = "asset_id, alias, resolved_at DESC NULLS LAST, prompt_release_audits.created_at DESC, prompt_release_audits.id DESC"
	err := s.db.WithContext(r.ctx).Model(&table.PromptReleaseAudit{}).
		Select("DISTINCT ON (asset_id, alias) asset_id, alias, to_version, resolved_at").
		Joins(join).Where("target_agent_id IS NULL").
		Where("prompt_release_audits.tenant_id = ? AND asset_id IN ? AND status = ?", r.identity.TenantID, ids, pv1.ReleaseStatusSucceeded).
		Order(ord).Find(&rows).Error
	for _, row := range rows {
		if out[row.AssetID] == nil {
			out[row.AssetID] = map[pv1.ReleaseAlias]successfulRelease{}
		}
		out[row.AssetID][row.Alias] = row
	}
	return out, err
}

func (s *Service) compatibility(r *request, a *av1.AliasResponse, to *pv1.ProjectVersion) (
	*pv1.CompatibilityResponse, error,
) {
	out := &pv1.CompatibilityResponse{
		Compatible: true, TargetVersion: to.Number,
		BreakingChanges: []pv1.CompatibilityIssue{}, Warnings: []pv1.CompatibilityIssue{},
	}
	if a.Target == nil {
		return out, nil
	}
	req := &av1.GetVersionRequest{VersionPath: av1.VersionPath{ArtifactPath: r.path(), VersionID: a.Target.ID}}
	raw, err := s.artifact.GetVersion(s.artCtx(r), req)
	if err != nil {
		return nil, artifactError(err)
	}
	from, err := r.versionView(raw, nil)
	if err != nil {
		return nil, err
	}
	res := promptspec.CheckCompatibility(*from.PromptPayload, *to.PromptPayload)
	out.CurrentVersion, out.Compatible = &from.Number, res.Compatible
	conv := func(in []promptspec.CompatibilityIssue) []pv1.CompatibilityIssue {
		list := make([]pv1.CompatibilityIssue, len(in))
		for i, x := range in {
			list[i] = pv1.CompatibilityIssue{Code: x.Code, Field: x.Path, Message: x.Message}
		}
		return list
	}
	out.BreakingChanges, out.Warnings = conv(res.BreakingChanges), conv(res.Warnings)
	return out, nil
}

func (s *Service) previewCompatibility(r *request, p pv1.AliasPath, in pv1.CompatibilityRequest) (
	*pv1.CompatibilityResponse, error,
) {
	if r.asset.Kind != pv1.AssetKindPrompt || !p.Alias.Valid() {
		return nil, invalid("Use a release alias on a prompt asset")
	}
	v, err := r.versionView(s.versionByNumber(r, in.TargetVersion))
	if err != nil {
		return nil, err
	}
	cur, err := s.aliasState(r, p.Alias)
	if err != nil {
		return nil, err
	}
	return s.compatibility(r, cur, v)
}

type auditReplay struct {
	Rollout                                                            *client.RolloutResult `json:",omitempty"`
	ForceMigrateActiveSessions                                         bool                  `json:",omitempty"`
	SubAgentName                                                       string                `json:",omitempty"`
	Fingerprint, TargetID                                              string                `json:",omitempty"`
	Failure                                                            *auditFailure         `json:",omitempty"`
	Checks                                                             int                   `json:",omitempty"`
	ResolutionKey, ResolutionFingerprint, ResolutionReason, ResolverID string                `json:",omitempty"`
}

type auditFailure struct {
	Status        int
	Code, Message string
	Normalized    bool `json:",omitempty"`
}

func replayMeta(row *table.PromptReleaseAudit) (m auditReplay) {
	if json.Unmarshal([]byte(row.RequestFingerprint), &m) != nil {
		m.Fingerprint = row.RequestFingerprint
	}
	return m
}

func (m auditReplay) fields(st pv1.ReleaseStatus, rev *int64) map[string]any {
	raw, _ := json.Marshal(m)
	f := map[string]any{"request_fingerprint": string(raw)}
	if st != pv1.ReleaseStatusPending {
		f["status"], f["lease_until"] = st, nil
	}
	if st == pv1.ReleaseStatusSucceeded || st == pv1.ReleaseStatusFailed {
		f["resolved_at"], f["to_alias_revision"] = gorm.Expr("CURRENT_TIMESTAMP"), rev
	}
	return f
}

func auditView(a *table.PromptReleaseAudit) pv1.ReleaseAudit {
	var evalID *string
	if a.EvalRunID != nil {
		evalID = new(a.EvalRunID.String())
	}
	m := replayMeta(a)
	return pv1.ReleaseAudit{
		TargetAgentID:              a.TargetAgentID,
		CanaryWeight:               a.CanaryWeight,
		ForceMigrateActiveSessions: m.ForceMigrateActiveSessions,
		SubAgentName:               m.SubAgentName,
		EvalRunID:                  evalID,
		ID:                         a.ID,
		TenantID:                   a.TenantID,
		ProjectID:                  a.ProjectID,
		AssetID:                    a.AssetID,
		Alias:                      a.Alias,
		Action:                     a.Action,
		Status:                     a.Status,
		LeaseUntil:                 a.LeaseUntil,
		FromVersion:                a.FromVersion,
		FromAliasRevision:          a.FromAliasRevision,
		ToVersion:                  a.ToVersion,
		ToAliasRevision:            a.ToAliasRevision,
		Force:                      a.Force,
		Reason:                     a.Reason,
		ActorID:                    a.ActorID,
		RequestKey:                 a.RequestKey,
		CreatedAt:                  a.CreatedAt,
		ResolvedAt:                 a.ResolvedAt,
		ResolutionReason:           m.ResolutionReason,
	}
}

func auditStatus(a *table.PromptReleaseAudit, m auditReplay) (*pv1.ReleaseAudit, error) {
	switch a.Status {
	case pv1.ReleaseStatusSucceeded:
		return new(auditView(a)), nil
	case pv1.ReleaseStatusFailed:
		if f := m.Failure; f == nil {
			return nil, conflict(pv1.CodeRevisionConflict, "Release was closed as failed")
		} else if f.Normalized {
			return nil, failure(f.Status, f.Code, f.Message)
		}
		return nil, artifactFailure(m.Failure.Status, m.Failure.Code, m.Failure.Message)
	case pv1.ReleaseStatusPending:
		return nil, conflict(pv1.CodeReleaseOperationPending, "A release is pending")
	case pv1.ReleaseStatusUnknown:
		return nil, failure(503, pv1.CodeReleaseOutcomeUnknown, "A release requires manual resolution")
	}
	return nil, errors.New("invalid release audit state")
}

func (s *Service) lookupReleaseRow(
	r *request,
	name pv1.ReleaseAlias,
	fp string,
	pre bool,
) (*table.PromptReleaseAudit, error) {
	var row table.PromptReleaseAudit
	active := []pv1.ReleaseStatus{pv1.ReleaseStatusPending, pv1.ReleaseStatusUnknown}
	order := clause.OrderBy{Expression: clause.Expr{SQL: "(request_key = ?) DESC", Vars: []any{r.requestKey}}}
	cond := "(request_key = ? OR (asset_id = ? AND alias = ? AND status IN ?))"
	db := s.db.WithContext(r.ctx).
		Where("tenant_id = ? AND project_id = ?", r.identity.TenantID, r.identity.ProjectID)
	err := db.Order(order).Take(&row, cond, r.requestKey, r.asset.ID, name, active).Error
	m := replayMeta(&row)
	if err == nil && row.RequestKey == r.requestKey {
		if m.Fingerprint != fp {
			return nil, keyMismatch("a different release")
		}
	} else if pre && (err == nil || errors.Is(err, gorm.ErrRecordNotFound)) && r.asset.ArchivedAt != nil {
		return nil, conflict(pv1.CodeArtifactArchived, "Asset is archived")
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *Service) lookupRelease(r *request, name pv1.ReleaseAlias, fp string, pre bool) (*pv1.ReleaseAudit, error) {
	row, err := s.lookupReleaseRow(r, name, fp, pre)
	if err != nil {
		return nil, err
	}
	return auditStatus(row, replayMeta(row))
}

func (s *Service) promote(r *request, p pv1.AliasPath, in pv1.ReleaseRequest) (*pv1.ReleaseAudit, error) {
	return s.release(r, p.Alias, pv1.ReleaseActionPromote, in)
}

func (s *Service) rollback(r *request, p pv1.AliasPath, in pv1.RollbackRequest) (*pv1.ReleaseAudit, error) {
	return s.release(
		r,
		p.Alias,
		pv1.ReleaseActionRollback,
		pv1.ReleaseRequest{TargetVersion: in.TargetVersion, Force: in.Force, Reason: in.Reason},
	)
}

func (s *Service) release(r *request, name pv1.ReleaseAlias, act pv1.ReleaseAction, in pv1.ReleaseRequest) (
	*pv1.ReleaseAudit, error,
) {
	if r.asset.Kind != pv1.AssetKindPrompt || !name.Valid() {
		return nil, invalid("Use a release alias on a prompt asset")
	}
	if (act == pv1.ReleaseActionRollback || in.Force) && strings.TrimSpace(in.Reason) == "" {
		return nil, invalid("rollback or force requires a nonempty reason")
	}
	prod := name == pv1.AliasProduction
	manageOK := in.Force || (prod && r.asset.ProdRequireAdmin)
	if manageOK {
		if err := s.requireManage(r); err != nil {
			return nil, err
		}
	}
	fp, err := digest(in)
	if err != nil {
		return nil, err
	}
	if prior, err := s.lookupRelease(r, name, fp, true); !errors.Is(err, gorm.ErrRecordNotFound) {
		return prior, err
	}
	target, err := r.versionView(s.versionByNumber(r, in.TargetVersion))
	if err != nil {
		return nil, err
	}
	cur, err := s.aliasState(r, name)
	if err != nil {
		return nil, err
	}
	if prod && cur.Target != nil {
		res, err := s.compatibility(r, cur, target)
		if err != nil {
			return nil, err
		}
		if !res.Compatible && !in.Force {
			d := pv1.CompatibilityDetails{BreakingChanges: res.BreakingChanges, Warnings: res.Warnings}
			e := conflict(pv1.CodeSchemaIncompatible, "Target version is incompatible")
			return nil, &detailedError{ErrorResponse: e, details: d}
		}
	}
	if api := s.checkRemoteActive(r); api != nil {
		return nil, api
	}
	rawMeta, _ := json.Marshal(auditReplay{Fingerprint: fp, TargetID: target.VersionID})
	row := table.PromptReleaseAudit{
		ID: uuid.New(), TenantID: r.identity.TenantID, ProjectID: r.identity.ProjectID, AssetID: r.asset.ID,
		Alias: name, Action: act, Status: pv1.ReleaseStatusPending, FromAliasRevision: cur.Revision,
		ToVersion: target.Number, Force: in.Force, Reason: in.Reason, ActorID: r.identity.ActorID,
		RequestKey: r.requestKey, RequestFingerprint: string(rawMeta),
	}
	if cur.Target != nil {
		row.FromVersion = &cur.Target.Sequence
	}
	admitted, err := s.admitRelease(r, &row, in, manageOK)
	if err != nil {
		return nil, err
	}
	if !admitted {
		prior, err := s.lookupRelease(r, name, fp, false)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, conflict(pv1.CodeReleaseOperationPending, "Another release acquired the alias")
		}
		return prior, err
	}
	call := *r
	var cancel context.CancelFunc
	call.ctx, cancel = context.WithDeadline(r.ctx, *row.LeaseUntil)
	defer cancel()
	recheck := s.checkRemoteActive(&call)
	m, status, api := replayMeta(&row), pv1.ReleaseStatusSucceeded, recheck
	var rev *int64
	if api == nil {
		out, err := s.artifact.PutAlias(s.artCtx(&call), &av1.PutAliasRequest{
			AliasPath: av1.AliasPath{ArtifactPath: r.path(), Name: string(row.Alias)},
			VersionID: m.TargetID, ExpectedRevision: &row.FromAliasRevision,
		})
		up, rejected := errors.AsType[*av1.ErrorResponse](err)
		switch {
		case err == nil && applied(&row, m, out) && out.ArtifactID == r.asset.ArtifactID &&
			out.Target.ArtifactID == r.asset.ArtifactID && out.Name == string(row.Alias):
			rev = &out.Revision
		case rejected && !client.IsOperationOutcomeUnknown(err) &&
			up.Status >= 400 && up.Status < 500 && up.Status != 408 && up.Status != 429:
			api = artifactError(err)
		default:
			return nil, failure(503, pv1.CodeReleaseOutcomeUnknown, "Release outcome unknown")
		}
	}
	if api != nil {
		status = pv1.ReleaseStatusFailed
		m.Failure = &auditFailure{Status: api.Status, Code: api.Code, Message: api.Message, Normalized: true}
	}
	ctx, stop := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer stop()
	wdb := s.db.WithContext(ctx)
	ch := wdb.Model(&row).Where("status = ?", pv1.ReleaseStatusPending).
		Clauses(clause.Returning{}).Updates(m.fields(status, rev))
	switch {
	case ch.Error != nil:
		return nil, failure(503, pv1.CodeReleaseOutcomeUnknown, "Release outcome unrecorded")
	case recheck != nil:
		return nil, recheck
	case ch.RowsAffected == 0 && wdb.Take(&row, "id = ?", row.ID).Error != nil:
		return nil, failure(503, pv1.CodeReleaseOutcomeUnknown, "Release outcome unreadable")
	}
	return auditStatus(&row, replayMeta(&row))
}

// admitRelease serializes policy checks and lease acquisition against archival and policy edits.
func (s *Service) admitRelease(
	r *request,
	row *table.PromptReleaseAudit,
	in pv1.ReleaseRequest,
	manageOK bool,
) (bool, error) {
	name, act := row.Alias, row.Action
	prod := name == pv1.AliasProduction || act == pv1.ReleaseActionAgentCanaryPromote
	var admitted bool
	permChanged := errors.New("production manage requirement changed")
	insert := func(tx *gorm.DB) error {
		locked, err := tryArchiveLock(tx, "SELECT pg_try_advisory_xact_lock_shared(?, ?)", r.asset.ID)
		if err != nil {
			return err
		}
		if !locked {
			return conflict(pv1.CodeReleaseOperationPending, "Asset archival is in progress")
		}
		a, err := r.loadAsset(tx.Clauses(clause.Locking{Strength: "UPDATE"}), row.AssetID)
		switch {
		case err != nil:
			return err
		case a.ArchivedAt != nil:
			return conflict(pv1.CodeArtifactArchived, "Asset is archived")
		case !manageOK && prod && a.ProdRequireAdmin:
			return permChanged
		}
		if prod && a.ProdRequireEval && act == pv1.ReleaseActionRollback {
			var prior table.PromptReleaseAudit
			err := tx.Select("id").
				Where("tenant_id = ? AND project_id = ? AND asset_id = ?", row.TenantID, row.ProjectID, row.AssetID).
				Where("alias = ? AND status = ? AND to_version = ?", name, pv1.ReleaseStatusSucceeded, row.ToVersion).
				Take(&prior).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return conflict(
					pv1.CodeEvalGateFailed,
					"Version was never released to production. Use promote instead",
				)
			}
			if err != nil {
				return err
			}
		} else if prod && (a.ProdRequireEval || row.TargetAgentID != nil && in.EvalRunID != nil) {
			row.EvalRunID, err = passingEval(tx, r, in)
			if err != nil {
				return err
			}
		}
		if err := tx.Raw("SELECT clock_timestamp()").Scan(&row.CreatedAt).Error; err != nil {
			return err
		}
		row.LeaseUntil = new(row.CreatedAt.Add(client.ReleaseLeaseDuration))
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(row)
		admitted = res.RowsAffected == 1
		return res.Error
	}
	db := s.db.WithContext(r.ctx)
	err := db.Transaction(insert)
	if errors.Is(err, permChanged) {
		if err = s.requireManage(r); err == nil {
			manageOK = true
			err = db.Transaction(insert)
		}
	}
	return admitted, err
}

func (s *Service) listAudits(r *request, in pv1.ListAuditsRequest) (*pv1.ListAuditsResponse, error) {
	id := r.identity
	db := s.db.WithContext(r.ctx).Model(&table.PromptReleaseAudit{}).
		Where("tenant_id = ? AND project_id = ? AND asset_id = ?", id.TenantID, id.ProjectID, r.asset.ID)
	if in.Alias != nil {
		if !in.Alias.Valid() {
			return nil, invalid("Invalid release alias")
		}
		db = db.Where("alias = ?", *in.Alias)
	}
	type cur struct {
		CreatedAt time.Time
		ID        uuid.UUID
	}
	if in.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(in.Cursor)
		var c cur
		if err != nil || json.Unmarshal(raw, &c) != nil || c.CreatedAt.IsZero() || c.ID == uuid.Nil {
			return nil, invalid("Invalid audit cursor")
		}
		db = db.Where("(created_at,id) < (?,?)", c.CreatedAt, c.ID)
	}
	rows, more, err := pageRows[table.PromptReleaseAudit](db.Order("created_at DESC, id DESC"), in.Limit)
	if err != nil {
		return nil, err
	}
	out := pv1.ListAuditsResponse{Items: make([]pv1.ReleaseAudit, len(rows))}
	if more {
		last := rows[len(rows)-1]
		raw, _ := json.Marshal(cur{CreatedAt: last.CreatedAt, ID: last.ID})
		out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	for i := range rows {
		out.Items[i] = auditView(&rows[i])
	}
	return &out, nil
}

func (s *Service) resolveAudit(r *request, path pv1.AuditPath, in pv1.ResolveAuditRequest) (*pv1.ReleaseAudit, error) {
	id, err := uuid.Parse(path.AuditID)
	if err != nil {
		return nil, notFound("Audit")
	}
	if strings.TrimSpace(in.Reason) == "" {
		return nil, invalid("Provide a nonempty reason")
	}
	fp, err := digest(in)
	if err != nil {
		return nil, err
	}
	var row table.PromptReleaseAudit
	if err := s.db.WithContext(r.ctx).Transaction(func(tx *gorm.DB) error {
		q := tx.WithContext(r.ctx).Model(&table.PromptReleaseAudit{}).
			Where("tenant_id = ? AND project_id = ? AND asset_id = ?", r.identity.TenantID, r.identity.ProjectID, r.asset.ID)
		if err := q.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&row, "id = ?", id).Error; err != nil {
			return err
		}
		m := replayMeta(&row)
		if m.ResolutionKey == r.requestKey {
			if m.ResolutionFingerprint != fp {
				return keyMismatch("a different resolution")
			}
			return nil
		}
		if row.Status != pv1.ReleaseStatusUnknown {
			return conflict(pv1.CodeRevisionConflict, "Only unknown releases can be resolved")
		}
		// A successful Agent CAS advances exactly one revision. Never bind a
		// manually confirmed candidate to an unrelated later rollout.
		if row.TargetAgentID != nil && in.ResolvedStatus == pv1.ReleaseStatusSucceeded {
			next := row.FromAliasRevision + 1
			if in.ToAliasRevision != nil && *in.ToAliasRevision != next {
				return invalid("Confirmed Agent rollout revision must follow the expected revision")
			}
			in.ToAliasRevision = &next
		}
		m.ResolutionKey, m.ResolutionFingerprint = r.requestKey, fp
		m.ResolutionReason, m.ResolverID = in.Reason, r.identity.ActorID
		f := m.fields(in.ResolvedStatus, in.ToAliasRevision)
		return tx.Model(&row).Clauses(clause.Returning{}).Updates(f).Error
	}); err != nil {
		return nil, err
	}
	return new(auditView(&row)), nil
}

func (s *Service) checkRemoteActive(r *request) *pv1.ErrorResponse {
	remote, err := s.artifact.GetArtifact(s.artCtx(r), &av1.GetArtifactRequest{ArtifactPath: r.path()})
	if err != nil {
		return artifactError(err)
	}
	if remote.ID == r.asset.ArtifactID {
		switch remote.State {
		case av1.ArtifactActive:
			return nil
		case av1.ArtifactArchived:
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 3*time.Second)
			defer cancel()
			at := cmp.Or(remote.UpdatedAt, time.Now().UTC())
			q := s.db.WithContext(ctx).Model(&table.PromptAsset{})
			_ = q.Where("id = ? AND archived_at IS NULL", r.asset.ID).Update("archived_at", at).Error
			return conflict(pv1.CodeArtifactArchived, "Asset is archived")
		}
	}
	return artUnavailable("Artifact Store returned an invalid asset")
}

func applied(row *table.PromptReleaseAudit, m auditReplay, a *av1.AliasResponse) bool {
	return a != nil && a.Target != nil && a.Revision > row.FromAliasRevision &&
		a.Revision-1 == row.FromAliasRevision && a.Target.ID == m.TargetID && a.Target.Sequence == row.ToVersion
}

// ReconcileExpired expires abandoned evaluations and checks pending releases against Artifact Store.
func (s *Service) ReconcileExpired(ctx context.Context) error {
	errs := expireEvals(s.db.WithContext(ctx))
	var rows []table.PromptReleaseAudit
	db := s.db.WithContext(ctx).
		Where("status = ? AND lease_until < NOW()", pv1.ReleaseStatusPending).
		Session(&gorm.Session{})
	if err := db.Order("lease_until ASC, id ASC").Limit(100).Find(&rows).Error; err != nil {
		return errors.Join(errs, err)
	}
	for i := range rows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		row := &rows[i]
		fields, err := func() (map[string]any, error) {
			m := replayMeta(row)
			// The reconciler cannot inspect an owner-only Agent using service credentials.
			if row.TargetAgentID != nil {
				return map[string]any{"status": pv1.ReleaseStatusUnknown}, nil
			}
			a, err := table.GetPromptAsset(ctx, s.db, row.TenantID, projectPtr(row.ProjectID), row.AssetID)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return map[string]any{"status": pv1.ReleaseStatusUnknown, "lease_until": nil}, nil
			}
			if err != nil {
				return nil, err
			}
			call, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			id := client.ArtifactIdentity{
				TenantID:  row.TenantID,
				ProjectID: row.ProjectID,
				ActorID:   row.ActorID,
			}
			r := &request{ctx: call, asset: a, identity: id}
			cur, err := s.aliasState(r, row.Alias)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err != nil {
				if m.Checks++; m.Checks < 3 {
					return m.fields(pv1.ReleaseStatusPending, nil), nil
				}
				return m.fields(pv1.ReleaseStatusUnknown, nil), nil
			}
			same := (row.FromVersion == nil && cur.Target == nil) ||
				(row.FromVersion != nil && cur.Target != nil && *row.FromVersion == cur.Target.Sequence)
			if cur.Revision == row.FromAliasRevision && same {
				m.Failure = &auditFailure{
					Status: 409, Code: pv1.CodeRevisionConflict,
					Message: "Alias update did not take effect", Normalized: true,
				}
				return m.fields(pv1.ReleaseStatusFailed, nil), nil
			}
			if m.TargetID == "" && cur.Target != nil && cur.Target.Sequence == row.ToVersion {
				if v, err := s.versionByNumber(r, row.ToVersion); err == nil {
					m.TargetID = v.ID
				}
			}
			if applied(row, m, cur) {
				return m.fields(pv1.ReleaseStatusSucceeded, &cur.Revision), nil
			}
			return m.fields(pv1.ReleaseStatusUnknown, nil), nil
		}()
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		ch := db.Model(row).Where("request_fingerprint = ?", row.RequestFingerprint).Updates(fields)
		errs = errors.Join(errs, ch.Error)
		if ch.RowsAffected == 1 && fields["status"] == pv1.ReleaseStatusUnknown {
			logger.Warnf(ctx, "Release audit %s for alias %s requires manual resolution", row.ID, row.Alias)
		}
	}
	return errs
}

// NewReconcileManager schedules one pending lease scan per cron tick.
func (s *Service) NewReconcileManager(interval time.Duration) (*cron.TaskManager, error) {
	if interval < 0 {
		return nil, errors.New("ReconcileInterval must be non-negative")
	}
	interval = cmp.Or(interval, 5*time.Second)
	if rem := interval % time.Second; rem != 0 {
		interval -= rem
		if interval <= time.Duration(1<<63-1)-time.Second {
			interval += time.Second
		}
	}
	mgr, err := cron.NewTaskManager(interval, 1, true)
	if err != nil {
		return nil, err
	}
	mgr.SetErrorHandler(func(err error) {
		if !errors.Is(err, context.Canceled) {
			logger.Errorf(context.Background(), "Release reconciliation failed: %v", err)
		}
	})
	t := reconcileTask(s.ReconcileExpired)
	if err := mgr.RegisterSyncHandler(func(context.Context) (map[string]*cron.PeriodTask, error) {
		return map[string]*cron.PeriodTask{t.Name(): cron.NewPeriodTask(t, nil, cron.Recreate, true)}, nil
	}); err != nil {
		return nil, errors.Join(err, mgr.Stop(context.Background()))
	}
	return mgr, nil
}

type reconcileTask func(context.Context) error

func (reconcileTask) Name() string { return "prompt-release-reconciliation" }

func (reconcileTask) Init(context.Context) error { return nil }

func (t reconcileTask) Start(c context.Context) error { return t(c) }

func (reconcileTask) Stop(context.Context) error { return nil }

type pubMeta struct {
	RequestKey  string `json:"requestKey"`
	Fingerprint string `json:"requestFingerprint"`
}

func (r *request) versionView(v *av1.VersionResponse, err error) (*pv1.ProjectVersion, error) {
	if err != nil {
		return nil, err
	}
	u, err := promptspec.ParseArtifactURI(v.VersionURI)
	if err != nil || u.TenantID != r.identity.TenantID || u.ProjectID != r.identity.ProjectID ||
		u.ArtifactType != artifactType(r.asset.Kind) || u.ArtifactID != r.asset.ArtifactID ||
		u.VersionID != v.ID || v.ID == "" || v.ArtifactID != r.asset.ArtifactID || v.Sequence < 1 ||
		v.State != av1.VersionReady {
		return nil, artUnavailable("Artifact Store returned an invalid version")
	}
	out := &pv1.ProjectVersion{
		AssetID: r.asset.ID.String(), Kind: r.asset.Kind, VersionID: v.ID, Number: v.Sequence,
		VersionURI: v.VersionURI, CreatedBy: v.CreatedBy, PublishedAt: v.PublishedAt,
	}
	if r.asset.Kind == pv1.AssetKindPrompt {
		var p promptspec.PromptVersionPayload
		if json.Unmarshal(v.Payload, &p) == nil && p.SchemaVersion == promptspec.PromptSchemaVersion &&
			r.asset.PromptType != nil && p.PromptType == *r.asset.PromptType &&
			p.TemplateSyntax == promptspec.TemplateSyntax && p.ContentDigest != "" {
			out.PromptPayload = &p
			return out, nil
		}
	} else {
		var p promptspec.SnippetVersionPayload
		if json.Unmarshal(v.Payload, &p) == nil && p.SchemaVersion == promptspec.SnippetSchemaVersion &&
			p.ContentDigest != "" {
			out.SnippetPayload = &p
			return out, nil
		}
	}
	return nil, artUnavailable("Artifact Store returned invalid version content")
}

func (s *Service) versionByNumber(r *request, n int64) (*av1.VersionResponse, error) {
	if n < 1 {
		return nil, invalid("versionNumber must be positive")
	}
	res, err := s.artifact.ListVersions(s.artCtx(r), &av1.ListVersionsRequest{
		ArtifactPath: r.path(), PageQuery: av1.PageQuery{Limit: 1}, Number: strconv.FormatInt(n, 10),
	})
	if err != nil {
		return nil, artifactError(err)
	}
	if len(res.Items) == 0 {
		return nil, notFound("Version")
	}
	if v := &res.Items[0]; v.Sequence == n && v.ArtifactID == r.asset.ArtifactID && v.State == av1.VersionReady {
		return v, nil
	}
	return nil, artUnavailable("Artifact Store returned an invalid version")
}

func (s *Service) getVersion(r *request, in pv1.VersionPath) (*pv1.ProjectVersion, error) {
	n, err := positive(in.Number)
	if err != nil {
		return nil, err
	}
	return r.versionView(s.versionByNumber(r, n))
}

func (s *Service) listVersions(r *request, in pv1.ListVersionsRequest) (*pv1.ListVersionsResponse, error) {
	res, err := s.artifact.ListVersions(s.artCtx(r), &av1.ListVersionsRequest{
		ArtifactPath: r.path(), PageQuery: av1.PageQuery{Limit: in.Limit, Cursor: in.Cursor},
	})
	if err != nil {
		return nil, artifactError(err)
	}
	views, linked := make([]*pv1.ProjectVersion, len(res.Items)), []int64{}
	for i := range res.Items {
		v, err := r.versionView(&res.Items[i], nil)
		if err != nil {
			return nil, err
		}
		views[i] = v
		if v.Number <= r.asset.LatestVersion && v.PromptPayload != nil && len(v.PromptPayload.Snippets) > 0 {
			linked = append(linked, v.Number)
		}
	}
	counts := make(map[int64]int64, len(linked))
	if len(linked) > 0 {
		var rows []struct{ PromptVersion, Count int64 }
		q := s.db.WithContext(r.ctx).Model(&table.PromptDependency{}).
			Where("tenant_id = ? AND prompt_asset_id = ? AND prompt_version IN ?", r.identity.TenantID, r.asset.ID, linked)
		q = q.Select("prompt_version, COUNT(*) AS count").Group("prompt_version")
		if err := q.Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			counts[row.PromptVersion] = row.Count
		}
	}
	items := make([]pv1.VersionSummary, len(views))
	for i, v := range views {
		var want int64
		var msg string
		if p := v.PromptPayload; p != nil {
			want, msg = int64(len(p.Snippets)), p.CommitMessage
		} else {
			msg = v.SnippetPayload.CommitMessage
		}
		if v.Number > r.asset.LatestVersion || counts[v.Number] < want {
			if err := s.recordVersion(r, v); err != nil {
				return nil, err
			}
		}
		items[i] = pv1.VersionSummary{
			VersionID: v.VersionID, Number: v.Number, VersionURI: v.VersionURI,
			CommitMessage: msg, CreatedBy: v.CreatedBy, PublishedAt: v.PublishedAt,
		}
	}
	return &pv1.ListVersionsResponse{Items: items, NextCursor: res.NextCursor}, nil
}

func (s *Service) snippetAsset(r *request, uri promptspec.ArtifactURI) (*table.PromptAsset, error) {
	var a table.PromptAsset
	err := table.ScopePromptAssets(s.db.WithContext(r.ctx), r.identity.TenantID, projectPtr(uri.ProjectID)).
		Where("kind = ? AND artifact_id = ?", pv1.AssetKindSnippet, uri.ArtifactID).Take(&a).Error
	return &a, err
}

func (s *Service) compilePrompt(r *request, src promptspec.PromptSourcePayload, msg string) (
	promptspec.PromptVersionPayload, error,
) {
	var zero promptspec.PromptVersionPayload
	src.Snippets = maps.Clone(src.Snippets)
	snippets := make(map[string]promptspec.SnippetVersionPayload, len(src.Snippets))
	tenantOK := r.identity.ProjectID == ""
	for _, alias := range slices.Sorted(maps.Keys(src.Snippets)) {
		ref := src.Snippets[alias]
		uri, _ := promptspec.ParseArtifactURI(ref.ArtifactURI)
		if uri.ProjectID == "" && !tenantOK {
			if ok, err := s.canReadScope(r, ""); err != nil {
				return zero, err
			} else if !ok {
				return zero, failure(403, pv1.CodeSnippetAccessDenied, "Snippet access denied")
			}
			tenantOK = true
		}
		a, err := s.snippetAsset(r, uri)
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			return zero, failure(400, pv1.CodeSnippetReferenceInvalid, "Snippet not registered")
		case err != nil:
			return zero, err
		case a.ArchivedAt != nil:
			return zero, conflict(pv1.CodeSnippetArchived, "Referenced snippet is archived")
		}
		sn := *r
		sn.asset, sn.identity.ProjectID = a, uri.ProjectID
		res, err := s.artifact.Resolve(s.artCtx(&sn), &av1.ResolveRequest{URI: ref.ArtifactURI})
		switch {
		case isMissing(err):
			return zero, failure(400, pv1.CodeSnippetReferenceInvalid, "Snippet version missing")
		case err != nil:
			if api := artifactError(err); api.Status == 403 {
				return zero, failure(403, pv1.CodeSnippetAccessDenied, "Snippet access denied")
			} else {
				return zero, api
			}
		case res.Artifact.State == av1.ArtifactArchived:
			return zero, conflict(pv1.CodeSnippetArchived, "Referenced snippet is archived")
		case res.Artifact.ID != a.ArtifactID || !matchesArtifact(&res.Artifact, a.Kind, sn.identity.TenantID, sn.identity.ProjectID) ||
			res.Version == nil || res.Version.ID != uri.VersionID:
			return zero, failure(400, pv1.CodeSnippetReferenceInvalid, "Snippet scope mismatch")
		}
		v, err := sn.versionView(res.Version, nil)
		if err != nil {
			return zero, err
		}
		snippets[alias] = *v.SnippetPayload
		if ref.ContentDigest == "" {
			ref.ContentDigest = v.SnippetPayload.ContentDigest
			src.Snippets[alias] = ref
		}
	}
	return promptspec.CompilePrompt(src, snippets, promptspec.CompileOptions{
		TenantID: r.identity.TenantID, ProjectID: r.identity.ProjectID,
		AllowTenantShared: true, CommitMessage: msg,
	})
}

func (s *Service) publishVersion(r *request, in pv1.PublishVersionRequest) (*pv1.PublishVersionResponse, error) {
	switch {
	case (in.DraftID == "") != (in.ExpectedDraftRevision == nil) ||
		(in.ExpectedDraftRevision != nil && (*in.ExpectedDraftRevision < 1 || in.PromptSource != nil || in.SnippetSource != nil)):
		return nil, invalid("Provide draftID and expectedDraftRevision, or an inline source")
	case in.DraftID == "" && (in.PromptSource != nil) == (in.SnippetSource != nil):
		return nil, invalid("Provide one inline source")
	case utf8.RuneCountInString(in.DraftID) > 64:
		return nil, invalid("Invalid draftID")
	}
	fp, err := digest(in)
	if err != nil {
		return nil, err
	}
	ann := pubMeta{RequestKey: r.requestKey, Fingerprint: fp}
	v, err := func() (*av1.VersionResponse, error) {
		if err := r.writable(); err != nil {
			return nil, err
		}
		src := in.DraftSource
		if in.DraftID != "" {
			d, err := s.fetchDraft(r, in.DraftID, in.ExpectedDraftRevision)
			if err != nil {
				return nil, err
			}
			if src, err = parseSource(r.asset.Kind, d.Payload); err != nil {
				return nil, err
			}
		}
		if _, err := r.validateSource(src); err != nil {
			return nil, err
		}
		var payload any
		if src.SnippetSource != nil {
			payload, err = promptspec.CompileSnippet(*src.SnippetSource, in.CommitMessage)
		} else {
			payload, err = s.compilePrompt(r, *src.PromptSource, in.CommitMessage)
		}
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		meta, _ := json.Marshal(ann)
		req := &av1.CreateVersionRequest{
			ArtifactPath: r.path(), RequestKey: ann.RequestKey,
			Payload: raw, Protected: true, Annotations: meta,
		}
		out, err := s.artifact.CreateVersion(s.artCtx(r), req)
		if err != nil {
			return nil, artifactError(err)
		}
		return out, nil
	}()
	if api, ok := errors.AsType[*pv1.ErrorResponse](err); ok && (api.Code == pv1.CodeArtifactArchived ||
		api.Code == pv1.CodeSnippetArchived || api.Code == pv1.CodeRevisionConflict ||
		api.Code == pv1.CodeIdempotentParameterMismatch || (in.DraftID != "" && api.Status == 404)) {
		if prior, lerr := s.findPublication(r, ann); lerr != nil {
			return nil, lerr
		} else if prior != nil {
			v, err = prior, nil
		}
	}
	resolved, err := r.versionView(v, err)
	if err != nil {
		return nil, err
	}
	if err := s.recordVersion(r, resolved); err != nil {
		return nil, err
	}
	var reason pv1.DraftRetainedReason
	if in.DraftID != "" {
		dp := av1.DraftPath{ArtifactPath: r.path(), DraftID: in.DraftID}
		req := &av1.DeleteDraftRequest{DraftPath: dp, ExpectedRevision: in.ExpectedDraftRevision}
		if !in.DeleteDraftAfterPublish {
			reason = pv1.DraftRetainedDeleteNotRequested
		} else if derr := s.artifact.DeleteDraft(s.artCtx(r), req); derr != nil && !isMissing(derr) {
			reason = pv1.DraftRetainedDeletionFailed
			if draftError(derr).Code == pv1.CodeRevisionConflict {
				reason = pv1.DraftRetainedRevisionConflict
			}
		}
	}
	out := pv1.PublishVersionResponse{Version: *resolved, DraftRetained: reason != "", DraftRetainedReason: reason}
	return &out, nil
}

func (s *Service) findPublication(r *request, want pubMeta) (*av1.VersionResponse, error) {
	for p := (av1.PageQuery{Limit: 100}); ; {
		req := &av1.ListVersionsRequest{ArtifactPath: r.path(), PageQuery: p}
		page, err := s.artifact.ListVersions(s.artCtx(r), req)
		if err != nil {
			return nil, artifactError(err)
		}
		for _, v := range page.Items {
			var prev pubMeta
			if json.Unmarshal(v.Annotations, &prev) == nil && prev.RequestKey == want.RequestKey {
				if prev.Fingerprint != want.Fingerprint {
					return nil, keyMismatch("a different publication")
				}
				return &v, nil
			}
		}
		switch page.NextCursor {
		case "":
			return nil, nil
		case p.Cursor:
			return nil, artUnavailable("Invalid version cursor")
		}
		p.Cursor = page.NextCursor
	}
}

func (r *request) checkSnippetURI(u string) error {
	return promptspec.ValidateSnippetRefURI(u, r.identity.TenantID, r.identity.ProjectID, true)
}

func (s *Service) recordVersion(r *request, v *pv1.ProjectVersion) error {
	var deps []table.PromptDependency
	if v.PromptPayload != nil {
		for alias, ref := range v.PromptPayload.Snippets {
			if err := r.checkSnippetURI(ref.ArtifactURI); err != nil {
				return err
			}
			uri, _ := promptspec.ParseArtifactURI(ref.ArtifactURI)
			a, err := s.snippetAsset(r, uri)
			if err != nil {
				return err
			}
			deps = append(deps, table.PromptDependency{
				TenantID: r.identity.TenantID, PromptAssetID: r.asset.ID, PromptVersion: v.Number,
				SnippetAssetID: a.ID, SnippetAlias: alias, SnippetVersionURI: ref.ArtifactURI,
			})
		}
	}
	return s.db.WithContext(r.ctx).Transaction(func(tx *gorm.DB) error {
		if len(deps) > 0 {
			q := tx.Clauses(clause.OnConflict{DoNothing: true})
			if err := q.CreateInBatches(deps, 100).Error; err != nil {
				return err
			}
		}
		return r.assetScope(tx.Model(&table.PromptAsset{})).
			Where("id = ? AND latest_version < ?", r.asset.ID, v.Number).
			Update("latest_version", gorm.Expr("GREATEST(latest_version, ?)", v.Number)).
			Error
	})
}

func (s *Service) resolve(r *request, in pv1.VersionSelector) (*pv1.ProjectVersion, error) {
	switch {
	case r.asset.Kind != pv1.AssetKindPrompt:
		return nil, invalid("Only prompt assets can be resolved")
	case (in.VersionNumber == nil) == (in.Alias == nil):
		return nil, invalid("Provide exactly one version number or alias")
	case in.VersionNumber != nil:
		return r.versionView(s.versionByNumber(r, *in.VersionNumber))
	case !in.Alias.Valid():
		return nil, invalid("alias must be staging, preview or production")
	}
	req := &av1.ResolveRequest{URI: artifactURI(r.asset) + "/aliases/" + string(*in.Alias)}
	res, err := s.artifact.Resolve(s.artCtx(r), req)
	if err != nil {
		return nil, artifactError(err)
	}
	if res.Version == nil || res.Artifact.ID != r.asset.ArtifactID ||
		!matchesArtifact(&res.Artifact, r.asset.Kind, r.identity.TenantID, r.identity.ProjectID) {
		return nil, artUnavailable("Artifact Store returned an invalid resolution")
	}
	return r.versionView(res.Version, nil)
}

func (s *Service) resolveQuery(r *request, req pv1.ResolveQuery) (*pv1.ProjectVersion, error) {
	if len(req.Aliases) > 1 || len(req.Versions) > 1 {
		return nil, invalid("Provide exactly one version number or alias")
	}
	var in pv1.VersionSelector
	if len(req.Aliases) == 1 {
		in.Alias = &req.Aliases[0]
	}
	if len(req.Versions) == 1 {
		n, err := positive(req.Versions[0])
		if err != nil {
			return nil, err
		}
		in.VersionNumber = &n
	}
	return s.resolve(r, in)
}

func (s *Service) render(r *request, in pv1.RenderRequest) (*pv1.RenderResponse, error) {
	p, err := s.renderSource(r, in)
	if err != nil {
		return nil, err
	}
	return renderPayload(p, in)
}

func (s *Service) renderSource(r *request, in pv1.RenderRequest) (*promptspec.PromptVersionPayload, error) {
	if r.asset.Kind != pv1.AssetKindPrompt {
		return nil, invalid("Only prompt assets can be rendered")
	}
	var p *promptspec.PromptVersionPayload
	if in.DraftID != nil {
		if in.Alias != nil || in.VersionNumber != nil || *in.DraftID == "" {
			return nil, invalid("Provide exactly one draftID, version number or alias")
		}
		d, err := r.draftView(s.fetchDraft(r, *in.DraftID, nil))
		if err != nil {
			return nil, err
		}
		if _, err := r.validateSource(d.DraftSource); err != nil {
			return nil, err
		}
		if compiled, err := s.compilePrompt(r, *d.PromptSource, ""); err != nil {
			return nil, err
		} else {
			p = &compiled
		}
	} else if v, err := s.resolve(r, in.VersionSelector); err != nil {
		return nil, err
	} else {
		p = v.PromptPayload
	}
	return p, nil
}

func renderPayload(p *promptspec.PromptVersionPayload, in pv1.RenderRequest) (*pv1.RenderResponse, error) {
	out := &pv1.RenderResponse{PromptType: p.PromptType, OutputSchema: p.OutputSchema}
	if p.PromptType == promptspec.TypeText {
		if in.Placeholders != nil {
			return out, invalid("placeholders are available only for chat prompts")
		}
		text, m, err := promptspec.RenderText(*p, nil, in.Variables)
		out.SystemPrompt, out.Manifest, out.VariablesDigest = &text, m, m.VariablesDigest
		return out, err
	}
	msgs, m, err := promptspec.RenderChat(*p, nil, in.Variables, in.Placeholders)
	out.Messages, out.Manifest, out.VariablesDigest = &msgs, m, m.VariablesDigest
	return out, err
}

func (s *Service) dependents(r *request) (*pv1.DependentsResponse, error) {
	if r.asset.Kind != pv1.AssetKindSnippet {
		return nil, invalid("Only snippet assets have dependents")
	}
	var rows []struct {
		pv1.Dependent `gorm:"embedded"`
		ArtifactID    string
	}
	db := table.DependenciesBySnippet(s.db.WithContext(r.ctx), r.identity.TenantID, r.asset.ID).
		Select("COALESCE(a.project_id, '') AS project_id, a.name AS prompt_name, a.artifact_id,"+
			" prompt_asset_id, prompt_version, snippet_alias, snippet_version_uri").
		Joins("JOIN prompt_assets a ON a.id = prompt_dependencies.prompt_asset_id AND a.tenant_id = prompt_dependencies.tenant_id").
		Where("a.kind = ?", pv1.AssetKindPrompt)
	if r.identity.ProjectID != "" {
		db = db.Where("a.project_id = ?", r.identity.ProjectID)
	}
	const ord = "a.id ASC, prompt_dependencies.prompt_version DESC, prompt_dependencies.snippet_alias"
	if err := db.Order(ord).Find(&rows).Error; err != nil {
		return nil, err
	}
	allowed, vis := map[string]bool{"": true, r.identity.ProjectID: true}, rows[:0]
	var ids []uuid.UUID
	for _, row := range rows {
		if _, ok := allowed[row.ProjectID]; !ok {
			if read, err := s.canReadScope(r, row.ProjectID); err != nil {
				return nil, err
			} else {
				allowed[row.ProjectID] = read
			}
		}
		if !allowed[row.ProjectID] {
			continue
		}
		if n := len(vis); n == 0 || vis[n-1].PromptAssetID != row.PromptAssetID {
			ids = append(ids, row.PromptAssetID)
		}
		vis = append(vis, row)
	}
	audits, err := s.latestSuccessfulReleases(r, ids)
	if err != nil {
		return nil, err
	}
	out := &pv1.DependentsResponse{ActiveItems: []pv1.Dependent{}, HistoricalItems: []pv1.Dependent{}}
	pr := *r
	var aliases map[int64][]pv1.ReleaseAlias
	for i, row := range vis {
		if i == 0 || vis[i-1].PromptAssetID != row.PromptAssetID {
			pr.asset, pr.identity.ProjectID = &table.PromptAsset{ArtifactID: row.ArtifactID}, row.ProjectID
			aliases = map[int64][]pv1.ReleaseAlias{}
			for _, name := range pv1.ReleaseAliases() {
				rel, ok := audits[row.PromptAssetID][name]
				if len(audits[row.PromptAssetID]) == 0 {
					st, err := s.aliasState(&pr, name)
					if err != nil {
						return nil, err
					}
					if st.Target != nil {
						rel.ToVersion, ok = st.Target.Sequence, true
					}
				}
				if ok {
					aliases[rel.ToVersion] = append(aliases[rel.ToVersion], name)
				}
			}
		}
		if row.Aliases = aliases[row.PromptVersion]; row.Aliases == nil {
			row.Aliases = []pv1.ReleaseAlias{}
			out.HistoricalItems = append(out.HistoricalItems, row.Dependent)
		} else {
			out.ActiveItems = append(out.ActiveItems, row.Dependent)
		}
	}
	return out, nil
}

var placeholderName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)

func (s *Service) fetchDraft(r *request, id string, rev *int64) (*av1.DraftResponse, error) {
	if id == "" || utf8.RuneCountInString(id) > 64 {
		return nil, invalid("Invalid draftID")
	}
	req := &av1.GetDraftRequest{DraftPath: av1.DraftPath{ArtifactPath: r.path(), DraftID: id}}
	d, err := s.artifact.GetDraft(s.artCtx(r), req)
	if err != nil {
		return nil, draftError(err)
	}
	if rev != nil && d.Revision != *rev {
		return nil, conflict(pv1.CodeRevisionConflict, "Draft revision changed")
	}
	return d, nil
}

func parseSource(kind pv1.AssetKind, payload json.RawMessage) (pv1.DraftSource, error) {
	var src pv1.DraftSource
	if kind == pv1.AssetKindPrompt {
		src.PromptSource = new(promptspec.PromptSourcePayload)
		if json.Unmarshal(payload, src.PromptSource) == nil {
			return src, nil
		}
	} else {
		src.SnippetSource = new(promptspec.SnippetSourcePayload)
		if json.Unmarshal(payload, src.SnippetSource) == nil {
			return src, nil
		}
	}
	return pv1.DraftSource{}, artUnavailable("Invalid draft content")
}

func (r *request) validateSource(src pv1.DraftSource) (json.RawMessage, error) {
	p, v := src.PromptSource, src.SnippetSource
	var target any
	switch {
	case p != nil && v == nil && r.asset.Kind == pv1.AssetKindPrompt:
		if r.asset.PromptType == nil || (p.PromptType != "" && p.PromptType != *r.asset.PromptType) ||
			(p.SchemaVersion != "" && p.SchemaVersion != promptspec.PromptSchemaVersion) ||
			(p.TemplateSyntax != "" && p.TemplateSyntax != promptspec.TemplateSyntax) {
			return nil, invalid("Prompt source mismatch")
		}
		p.SchemaVersion, p.TemplateSyntax = promptspec.PromptSchemaVersion, promptspec.TemplateSyntax
		p.PromptType = *r.asset.PromptType
		text := p.PromptType == promptspec.TypeText
		switch {
		case text && p.OutputSchema != nil:
			return nil, invalid("text prompts cannot specify outputSchema")
		case text && len(p.Body.Messages) != 0:
			return nil, invalid("text prompts cannot contain messages")
		case !text && (len(p.Body.Messages) == 0 || p.Body.Template != ""):
			return nil, invalid("chat prompts require body.messages")
		}
		if err := promptspec.ValidateVariablesSchema(p.VariablesSchema); err != nil {
			return nil, err
		}
		for _, m := range p.Body.Messages {
			switch m.Role {
			case promptspec.RolePlaceholder:
				if !placeholderName.MatchString(m.Name) || m.Template != "" {
					return nil, invalid("Chat placeholders require a valid name")
				}
			case promptspec.RoleSystem, promptspec.RoleUser, promptspec.RoleAssistant:
				if m.Name != "" || m.Required {
					return nil, invalid("Only chat placeholders can declare name or required")
				}
			default:
				return nil, invalid("Invalid chat message role")
			}
		}
		var mp struct {
			Temperature, TopP *float64
			MaxTokens         *int64
		}
		if b, err := json.Marshal(p.RecommendedModel); err != nil || json.Unmarshal(b, &mp) != nil ||
			(mp.Temperature != nil && (*mp.Temperature < 0 || *mp.Temperature > 2)) ||
			(mp.TopP != nil && (*mp.TopP < 0 || *mp.TopP > 1)) ||
			(mp.MaxTokens != nil && *mp.MaxTokens < 1) {
			return nil, invalid("Invalid recommendedModel parameters")
		}
		for _, ref := range p.Snippets {
			if err := r.checkSnippetURI(ref.ArtifactURI); err != nil {
				return nil, err
			}
		}
		target = p
	case v != nil && p == nil && r.asset.Kind == pv1.AssetKindSnippet:
		if (v.SchemaVersion != "" && v.SchemaVersion != promptspec.SnippetSchemaVersion) ||
			v.Category == "" || utf8.RuneCountInString(v.Category) > 64 || v.Content == "" {
			return nil, invalid("Invalid snippet source")
		}
		v.SchemaVersion = promptspec.SnippetSchemaVersion
		if _, err := promptspec.CompileSnippet(*v, ""); err != nil {
			return nil, err
		}
		target = v
	default:
		return nil, invalid("Provide one source matching the asset kind")
	}
	raw, err := json.Marshal(target)
	if err != nil {
		return nil, invalid("Source cannot be encoded as JSON")
	}
	if len(raw) > 256<<10 {
		return nil, failure(413, pv1.CodePayloadTooLarge, "Draft payload exceeds 256 KiB")
	}
	return raw, promptspec.ScanSecrets(string(raw))
}

func draftSummaryView(d *av1.DraftResponse) pv1.DraftSummary {
	var a struct {
		CreatedBy string `json:"createdBy"`
	}
	_ = json.Unmarshal(d.Annotations, &a)
	return pv1.DraftSummary{DraftID: d.ID, Revision: d.Revision, CreatedBy: a.CreatedBy, UpdatedAt: d.UpdatedAt}
}

func (r *request) draftView(d *av1.DraftResponse, err error) (*pv1.DraftResponse, error) {
	if err != nil {
		return nil, err
	}
	src, err := parseSource(r.asset.Kind, d.Payload)
	return &pv1.DraftResponse{
		DraftSummary: draftSummaryView(d), DraftSource: src,
		AssetID: r.asset.ID.String(), Kind: r.asset.Kind,
	}, err
}

func (s *Service) createDraft(r *request, in pv1.CreateDraftRequest) (*pv1.DraftResponse, error) {
	return s.writeDraft(r, in.DraftSource, in.SourceVersionNumber, "", nil)
}

func (s *Service) getDraft(r *request, p pv1.DraftPath) (*pv1.DraftResponse, error) {
	return r.draftView(s.fetchDraft(r, p.DraftID, nil))
}

func (s *Service) updateDraft(r *request, p pv1.DraftPath, in pv1.UpdateDraftRequest) (*pv1.DraftResponse, error) {
	return s.writeDraft(r, in.DraftSource, nil, p.DraftID, &in.ExpectedRevision)
}

func (s *Service) writeDraft(r *request, src pv1.DraftSource, fromVer *int64, id string, rev *int64) (
	*pv1.DraftResponse, error,
) {
	if err := r.writable(); err != nil {
		return nil, err
	}
	if fromVer != nil {
		if src.PromptSource != nil || src.SnippetSource != nil {
			return nil, invalid("Provide sourceVersionNumber or one inline source")
		}
		v, err := s.versionByNumber(r, *fromVer)
		if err != nil {
			return nil, err
		}
		if src, err = parseSource(r.asset.Kind, v.Payload); err != nil {
			return nil, err
		}
		if p := src.PromptSource; p != nil {
			for k, ref := range p.Snippets {
				ref.ContentDigest = ""
				p.Snippets[k] = ref
			}
		}
	}
	payload, err := r.validateSource(src)
	if err != nil {
		return nil, err
	}
	if rev == nil {
		ann, _ := json.Marshal(map[string]string{"createdBy": r.identity.ActorID})
		req := &av1.CreateDraftRequest{
			ArtifactPath: r.path(), RequestKey: r.requestKey, Payload: payload, Annotations: ann,
		}
		d, err := s.artifact.CreateDraft(s.artCtx(r), req)
		if err != nil {
			return nil, draftError(err)
		}
		return r.draftView(d, nil)
	}
	cur, err := s.fetchDraft(r, id, nil)
	if err != nil {
		return nil, err
	}
	dp := av1.DraftPath{ArtifactPath: r.path(), DraftID: id}
	req := &av1.UpdateDraftRequest{
		DraftPath: dp, RequestKey: r.requestKey, Payload: payload,
		Annotations: cur.Annotations, ExpectedRevision: rev, Files: []av1.FileReference{},
	}
	next, err := s.artifact.UpdateDraft(s.artCtx(r), req)
	if err != nil {
		return nil, draftError(err)
	}
	return r.draftView(&next.Draft, nil)
}

func (s *Service) listDrafts(r *request, in pv1.ListDraftsRequest) (*pv1.ListDraftsResponse, error) {
	req := &av1.ListDraftsRequest{
		ArtifactPath: r.path(), PageQuery: av1.PageQuery{Limit: min(in.Limit, 20), Cursor: in.Cursor},
	}
	drafts, err := s.artifact.ListDrafts(s.artCtx(r), req)
	if err != nil {
		return nil, draftError(err)
	}
	items := make([]pv1.DraftSummary, 0, len(drafts.Items))
	for _, d := range drafts.Items {
		full, err := s.fetchDraft(r, d.ID, nil)
		if serrors.IsStatusCode(err, http.StatusNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		items = append(items, draftSummaryView(full))
	}
	return &pv1.ListDraftsResponse{Items: items, NextCursor: drafts.NextCursor}, nil
}

func (s *Service) deleteDraft(r *request, in pv1.DeleteDraftRequest) (struct{}, error) {
	rev, err := positive(in.ExpectedRevision)
	if err != nil {
		return struct{}{}, err
	}
	dp := av1.DraftPath{ArtifactPath: r.path(), DraftID: in.DraftID}
	req := &av1.DeleteDraftRequest{DraftPath: dp, ExpectedRevision: &rev}
	if err := s.artifact.DeleteDraft(s.artCtx(r), req); err != nil {
		return struct{}{}, draftError(err)
	}
	return struct{}{}, nil
}
