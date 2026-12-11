package prompt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	serrors "github.com/FlyTOmeLight/server-go/errors"
	"github.com/FlyTOmeLight/server-go/logger"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

var assetName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func artifactType(kind promptv1.AssetKind) string {
	if kind == promptv1.AssetKindSnippet {
		return "prompt-snippet"
	}
	return string(promptv1.AssetKindPrompt)
}

func artifactURI(a *table.PromptAsset) string {
	scope := "artifact://" + url.PathEscape(a.TenantID)
	if a.ProjectID != nil {
		scope += "/projects/" + url.PathEscape(*a.ProjectID)
	}
	return scope + "/artifacts/" + artifactType(a.Kind) + "/" + url.PathEscape(a.ArtifactID)
}

func assetView(a *table.PromptAsset) *promptv1.AssetResponse {
	return &promptv1.AssetResponse{
		ID:               a.ID,
		TenantID:         a.TenantID,
		ProjectID:        a.ProjectID,
		Kind:             a.Kind,
		PromptType:       a.PromptType,
		Name:             a.Name,
		Description:      a.Description,
		ArtifactID:       a.ArtifactID,
		ArtifactURI:      artifactURI(a),
		LatestVersion:    a.LatestVersion,
		ProdRequireAdmin: a.ProdRequireAdmin,
		ProdRequireEval:  a.ProdRequireEval,
		Labels:           a.LabelsJSON,
		ArchivedAt:       a.ArchivedAt,
		CreatedAt:        a.CreatedAt,
		UpdatedAt:        a.UpdatedAt,
	}
}

func digest(value any) (string, error) {
	data, err := promptspec.CanonicalJSON(value)
	if err != nil {
		return "", invalid("Request cannot be encoded as canonical JSON")
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func (s *Service) assetScope(r *request) *gorm.DB {
	return table.ScopePromptAssets(s.db.WithContext(r.ctx).Model(&table.PromptAsset{}),
		r.identity.TenantID, projectPointer(r.identity.ProjectID))
}

func assetDBError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) &&
		(pg.ConstraintName == "uk_prompt_assets_project_name" || pg.ConstraintName == "uk_prompt_assets_tenant_name") {
		return failure(409, promptv1.CodeResourceAlreadyExists, "Asset name already exists")
	}
	return err
}

func (s *Service) createAsset(r *request, input promptv1.CreateAssetRequest) (*promptv1.AssetResponse, error) {
	if !assetName.MatchString(input.Name) || utf8.RuneCountInString(input.Description) > 1024 {
		return nil, invalid("Invalid asset name or description")
	}
	var promptType *promptspec.PromptType
	switch input.Kind {
	case promptv1.AssetKindPrompt:
		var value promptspec.PromptType
		if json.Unmarshal(input.PromptType, &value) != nil ||
			(value != promptspec.TypeText && value != promptspec.TypeChat) {
			return nil, invalid("promptType must be text or chat")
		}
		promptType = &value
	case promptv1.AssetKindSnippet:
		if input.PromptType != nil {
			return nil, invalid("snippet cannot specify promptType")
		}
	default:
		return nil, invalid("kind must be prompt or snippet")
	}
	if input.Labels == nil {
		input.Labels = map[string]string{}
	}
	key := r.key()
	// The wire DTO omits promptType for snippets. Their historical digest included null.
	fingerprint, err := digest(struct {
		promptv1.CreateAssetRequest
		PromptType json.RawMessage `json:"promptType"`
	}{CreateAssetRequest: input, PromptType: input.PromptType})
	if err != nil {
		return nil, err
	}
	// A deterministic UUIDv8 binds all create fields to the remote idempotency check.
	// Artifact names must start with a letter.
	keyDigest := sha256.Sum256([]byte(key))
	bodyDigest := sha256.Sum256([]byte(fingerprint))
	var id uuid.UUID
	copy(id[:8], keyDigest[:8])
	copy(id[8:], bodyDigest[:8])
	id[0] = (0xa+id[0]%6)<<4 | (id[0] & 0x0f)
	id[6] = (id[6] & 0x0f) | 0x80
	id[8] = (id[8] & 0x3f) | 0x80
	row := table.PromptAsset{
		ID: id, TenantID: r.identity.TenantID, ProjectID: projectPointer(r.identity.ProjectID),
		Kind: input.Kind, PromptType: promptType, Name: input.Name, Description: input.Description,
		ProdRequireAdmin: input.ProdRequireAdmin, LabelsJSON: input.Labels,
	}
	db := s.db.WithContext(r.ctx)
	existing, err := existingCreate(db, &row)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return assetView(existing), nil
	}
	remote, err := s.artifact.CreateArtifact(r.ctx, r.identity, &artifactv1.CreateArtifactRequest{
		Name: id.String(), Type: artifactType(row.Kind), ProjectID: row.ProjectID,
		VersionScheme: artifactv1.VersionSchemeInteger, RequestKey: key,
	})
	if err != nil {
		return nil, artifactError(err)
	}
	if remote.ID == "" || remote.Name != id.String() || remote.TenantID != row.TenantID ||
		!sameProject(
			remote.ProjectID,
			r.identity.ProjectID,
		) || remote.UserID != nil || remote.Type != artifactType(row.Kind) {
		return nil, failure(
			503,
			promptv1.CodeArtifactStoreUnavailable,
			"Artifact Store returned an invalid asset",
		)
	}
	row.ArtifactID = remote.ID
	err = db.Transaction(func(tx *gorm.DB) error {
		// Renames take the same lock, so the final name check and insert agree.
		if err := lockName(tx, r, row.Kind, row.Name); err != nil {
			return err
		}
		existing, err := existingCreate(tx, &row)
		if err != nil {
			return err
		}
		if existing != nil {
			row = *existing
			return nil
		}
		if remote.State == artifactv1.ArtifactArchived {
			return failure(
				409,
				promptv1.CodeResourceAlreadyExists,
				"Asset creation was superseded; use a new "+promptv1.HeaderIdempotencyKey,
			)
		}
		if remote.State != artifactv1.ArtifactActive {
			return failure(
				503,
				promptv1.CodeArtifactStoreUnavailable,
				"Artifact Store returned an invalid asset state",
			)
		}
		return tx.Create(&row).Error
	})
	if err != nil {
		api, ok := assetDBError(err).(*serrors.Error)
		if !ok {
			return nil, err
		}
		if api.Code == promptv1.CodeResourceAlreadyExists && remote.State == artifactv1.ArtifactActive {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
			defer cancel()
			_, cleanupErr := s.artifact.ArchiveArtifact(ctx, r.identity, &artifactv1.ArchiveArtifactRequest{
				ArtifactPath: artifactv1.ArtifactPath{ArtifactID: remote.ID},
			})
			if cleanupErr != nil {
				logger.Errorf(
					ctx,
					"Archive unregistered artifact %s after asset name conflict: %v",
					remote.ID,
					artifactError(cleanupErr),
				)
			}
		}
		return nil, api
	}
	return assetView(&row), nil
}

func existingCreate(db *gorm.DB, row *table.PromptAsset) (*table.PromptAsset, error) {
	var existing table.PromptAsset
	scope := table.ScopePromptAssets(db, row.TenantID, row.ProjectID).Session(&gorm.Session{})
	if err := scope.Take(&existing, "id = ?", row.ID).Error; err == nil {
		return &existing, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	err := scope.Take(&existing, "kind = ? AND LOWER(name) = LOWER(?)", row.Kind, row.Name).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	case bytes.Equal(existing.ID[:8], row.ID[:8]):
		// The prefix derives from the idempotency key; the suffix binds the body.
		return nil, failure(
			409,
			promptv1.CodeIdempotentParameterMismatch,
			promptv1.HeaderIdempotencyKey+" was used with different parameters",
		)
	default:
		return nil, failure(409, promptv1.CodeResourceAlreadyExists, "Asset name already exists")
	}
}

func lockName(tx *gorm.DB, r *request, kind promptv1.AssetKind, name string) error {
	fingerprint, err := digest(
		[]string{r.identity.TenantID, r.identity.ProjectID, string(kind), strings.ToLower(name)},
	)
	if err != nil {
		return err
	}
	key, err := strconv.ParseUint(fingerprint[:16], 16, 64)
	if err != nil {
		return err
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(?)", int64(key)).Error
}

func (s *Service) listAssets(r *request, input promptv1.ListAssetsRequest) (*promptv1.ListAssetsResponse, error) {
	p := input.PageQuery
	db := s.assetScope(r)
	if input.Kind != nil {
		kind := *input.Kind
		if kind != promptv1.AssetKindPrompt && kind != promptv1.AssetKindSnippet {
			return nil, invalid("Invalid kind")
		}
		db = db.Where("kind = ?", kind)
	}
	if input.PromptType != nil {
		typ := *input.PromptType
		if typ != promptspec.TypeText && typ != promptspec.TypeChat {
			return nil, invalid("Invalid promptType")
		}
		db = db.Where("prompt_type = ?", typ)
	}
	if q := input.Query; q != "" {
		if utf8.RuneCountInString(q) > 128 {
			return nil, invalid("query exceeds 128 characters")
		}
		q = "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(q) + "%"
		db = db.Where("(name ILIKE ? ESCAPE '!' OR description ILIKE ? ESCAPE '!')", q, q)
	}
	switch input.IncludeArchived {
	case "", "false":
		db = db.Where("archived_at IS NULL")
	case "true":
	default:
		return nil, invalid("includeArchived must be true or false")
	}
	if p.Cursor != "" {
		next, err := uuid.Parse(p.Cursor)
		if err != nil {
			return nil, invalid("Invalid cursor")
		}
		db = db.Where("id > ?", next)
	}
	var rows []table.PromptAsset
	if err := db.Order("id ASC").Limit(p.Limit + 1).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := promptv1.ListAssetsResponse{Items: make([]promptv1.AssetResponse, 0, len(rows))}
	if len(rows) > p.Limit {
		rows = rows[:p.Limit]
		out.NextCursor = rows[len(rows)-1].ID.String()
	}
	for i := range rows {
		out.Items = append(out.Items, *assetView(&rows[i]))
	}
	return &out, nil
}

func (s *Service) getAsset(r *request) (*promptv1.AssetResponse, error) {
	return assetView(r.asset), nil
}

func (s *Service) updateAsset(r *request, input promptv1.UpdateAssetRequest) (*promptv1.AssetResponse, error) {
	if input.ProdRequireEval != nil && *input.ProdRequireEval {
		return nil, failure(
			400,
			promptv1.CodeFeatureNotEnabled,
			"Production evaluation requirement is unavailable in M1",
		)
	}
	fields := []string{}
	updates := &table.PromptAsset{}
	if input.Name != nil {
		if !assetName.MatchString(*input.Name) {
			return nil, invalid("Invalid asset name")
		}
		fields = append(fields, "Name")
		updates.Name = *input.Name
	}
	if input.Description != nil {
		if utf8.RuneCountInString(*input.Description) > 1024 {
			return nil, invalid("Invalid asset description")
		}
		fields = append(fields, "Description")
		updates.Description = *input.Description
	}
	if input.Labels != nil {
		fields = append(fields, "LabelsJSON")
		updates.LabelsJSON = *input.Labels
	}
	if input.ProdRequireAdmin != nil {
		if err := s.requireManage(r); err != nil {
			return nil, err
		}
		fields = append(fields, "ProdRequireAdmin")
		updates.ProdRequireAdmin = *input.ProdRequireAdmin
	}
	if input.ProdRequireEval != nil && r.asset.ProdRequireEval {
		fields = append(fields, "ProdRequireEval")
	}
	if len(fields) == 0 {
		return assetView(r.asset), nil
	}
	err := s.db.WithContext(r.ctx).Transaction(func(tx *gorm.DB) error {
		if input.Name != nil {
			if err := lockName(tx, r, r.asset.Kind, *input.Name); err != nil {
				return err
			}
		}
		return tx.Model(r.asset).Select(fields).Updates(updates).Error
	})
	if err != nil {
		return nil, assetDBError(err)
	}
	return s.getAsset(r)
}

// PostgreSQL gives the two-integer lock keys their own namespace, separate
// from the single-integer locks used for asset names.
func archiveLockKeys(id uuid.UUID) (int32, int32) {
	return int32(binary.BigEndian.Uint32(id[:4])), int32(binary.BigEndian.Uint32(id[4:8]))
}

func (s *Service) archiveAsset(r *request) (*promptv1.AssetResponse, error) {
	if r.asset.ArchivedAt != nil {
		return assetView(r.asset), nil
	}
	var row *table.PromptAsset
	err := s.db.WithContext(r.ctx).Connection(func(conn *gorm.DB) error {
		conn = conn.Session(&gorm.Session{})
		// Artifact Store accepts alias writes on archived assets. Keep release
		// admission fenced across the remote call with a nonblocking session
		// lock. No row lock or database transaction spans that call.
		first, second := archiveLockKeys(r.asset.ID)
		var locked bool
		lockErr := conn.Raw("SELECT pg_try_advisory_lock(?, ?)", first, second).Scan(&locked).Error
		if lockErr != nil {
			discardArchiveConnection(conn)
			return lockErr
		}
		if !locked {
			return failure(409, promptv1.CodeReleaseOperationPending, "An asset operation is in progress")
		}
		defer func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 2*time.Second)
			defer cancel()
			if err := conn.WithContext(ctx).
				Exec("SELECT pg_advisory_unlock(?, ?)", first, second).
				Error; err != nil {
				discardArchiveConnection(conn)
			}
		}()

		var err error
		row, err = table.GetPromptAsset(
			r.ctx,
			conn,
			r.identity.TenantID,
			projectPointer(r.identity.ProjectID),
			r.asset.ID,
		)
		if err != nil || row.ArchivedAt != nil {
			return err
		}
		var inflight table.PromptReleaseAudit
		err = conn.Where("asset_id = ? AND status = ?", row.ID, promptv1.ReleaseStatusPending).
			Take(&inflight).
			Error
		if err == nil {
			_, err := auditStatus(&inflight)
			return err
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		remote, err := s.artifact.ArchiveArtifact(
			r.ctx,
			r.identity,
			&artifactv1.ArchiveArtifactRequest{ArtifactPath: r.path()},
		)
		if err != nil {
			return artifactError(err)
		}
		if remote.ID != row.ArtifactID || remote.State != artifactv1.ArtifactArchived {
			return failure(
				503,
				promptv1.CodeArtifactStoreUnavailable,
				"Artifact Store did not confirm archival",
			)
		}
		archived := remote.UpdatedAt
		if archived.IsZero() {
			archived = time.Now().UTC()
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
		defer cancel()
		return conn.WithContext(ctx).Model(row).Update("archived_at", archived).Error
	})
	if err != nil {
		return nil, err
	}
	return assetView(row), nil
}

func discardArchiveConnection(db *gorm.DB) {
	// If a session lock may still be held, close the connection instead of
	// returning it to the pool. GORM Connection installs a dedicated sql.Conn.
	conn := db.Statement.ConnPool.(*sql.Conn)
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}
