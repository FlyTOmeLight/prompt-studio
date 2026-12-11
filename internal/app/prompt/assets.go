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
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/table"
)

var assetName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

type assetResponse struct {
	ID               uuid.UUID         `json:"id"`
	TenantID         string            `json:"tenantID"`
	ProjectID        *string           `json:"projectID"`
	Kind             string            `json:"kind"`
	PromptType       *string           `json:"promptType"`
	Name             string            `json:"name"`
	Description      string            `json:"description"`
	ArtifactID       string            `json:"artifactID"`
	ArtifactURI      string            `json:"artifactURI"`
	LatestVersion    int64             `json:"latestVersion"`
	ProdRequireAdmin bool              `json:"prodRequireAdmin"`
	ProdRequireEval  bool              `json:"prodRequireEval"`
	Labels           map[string]string `json:"labels"`
	ArchivedAt       *time.Time        `json:"archivedAt"`
	CreatedAt        time.Time         `json:"createdAt"`
	UpdatedAt        time.Time         `json:"updatedAt"`
}

type listResponse[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"nextCursor,omitempty"`
}

func artifactType(kind string) string {
	if kind == kindSnippet {
		return "prompt-snippet"
	}
	return kindPrompt
}

func artifactURI(a *table.PromptAsset) string {
	return "artifact://" + url.PathEscape(a.TenantID) + "/projects/" + url.PathEscape(*a.ProjectID) +
		"/artifacts/" + artifactType(a.Kind) + "/" + url.PathEscape(a.ArtifactID)
}

func assetView(a *table.PromptAsset) assetResponse {
	return assetResponse{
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

func (s *Controller) assetScope(r *request) *gorm.DB {
	return s.db.WithContext(r.ctx).Model(&table.PromptAsset{}).
		Where("tenant_id = ? AND project_id = ?", r.identity.TenantID, r.identity.ProjectID)
}

func assetDBError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.ConstraintName == "uk_prompt_assets_project_name" {
		return failure(409, "ResourceAlreadyExists", "Asset name already exists")
	}
	return err
}

func (s *Controller) createAsset(r *request) (any, error) {
	var input struct {
		Kind             string            `json:"kind"`
		PromptType       json.RawMessage   `json:"promptType"`
		Name             string            `json:"name"`
		Description      string            `json:"description"`
		ProdRequireAdmin bool              `json:"prodRequireAdmin"`
		Labels           map[string]string `json:"labels"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	if !assetName.MatchString(input.Name) || utf8.RuneCountInString(input.Description) > 1024 {
		return nil, invalid("Invalid asset name or description")
	}
	var promptType *string
	switch input.Kind {
	case kindPrompt:
		var value string
		if json.Unmarshal(input.PromptType, &value) != nil || (value != "text" && value != "chat") {
			return nil, invalid("promptType must be text or chat")
		}
		promptType = &value
	case kindSnippet:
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
	fingerprint, err := digest(input)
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
		ID: id, TenantID: r.identity.TenantID, ProjectID: &r.identity.ProjectID,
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
		remote.ProjectID == nil || *remote.ProjectID != *row.ProjectID || remote.Type != artifactType(row.Kind) {
		return nil, failure(503, "ArtifactStoreUnavailable", "Artifact Store returned an invalid asset")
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
				"ResourceAlreadyExists",
				"Asset creation was superseded; use a new Idempotency-Key",
			)
		}
		if remote.State != artifactv1.ArtifactActive {
			return failure(
				503,
				"ArtifactStoreUnavailable",
				"Artifact Store returned an invalid asset state",
			)
		}
		return tx.Create(&row).Error
	})
	if err != nil {
		api, ok := assetDBError(err).(*apiError)
		if !ok {
			return nil, err
		}
		if api.code == "ResourceAlreadyExists" && remote.State == artifactv1.ArtifactActive {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
			defer cancel()
			_, cleanupErr := s.artifact.ArchiveArtifact(ctx, r.identity, &artifactv1.ArchiveArtifactRequest{
				ArtifactPath: artifactv1.ArtifactPath{ArtifactID: remote.ID},
			})
			if cleanupErr != nil {
				slog.ErrorContext(
					ctx,
					"Failed to archive unregistered artifact after asset name conflict",
					"artifactID",
					remote.ID,
					"error",
					cleanupErr,
				)
			}
		}
		return nil, api
	}
	return assetView(&row), nil
}

func existingCreate(db *gorm.DB, row *table.PromptAsset) (*table.PromptAsset, error) {
	var existing table.PromptAsset
	scope := db.Where("tenant_id = ? AND project_id = ?", row.TenantID, *row.ProjectID).Session(&gorm.Session{})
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
			"IdempotentParameterMismatch",
			"Idempotency-Key was used with different parameters",
		)
	default:
		return nil, failure(409, "ResourceAlreadyExists", "Asset name already exists")
	}
}

func lockName(tx *gorm.DB, r *request, kind, name string) error {
	fingerprint, err := digest([]string{r.identity.TenantID, r.identity.ProjectID, kind, strings.ToLower(name)})
	if err != nil {
		return err
	}
	key, err := strconv.ParseUint(fingerprint[:16], 16, 64)
	if err != nil {
		return err
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(?)", int64(key)).Error
}

func (s *Controller) listAssets(r *request) (any, error) {
	p, err := page(r)
	if err != nil {
		return nil, err
	}
	db := s.assetScope(r)
	if kind, ok := r.http.GetQuery("kind"); ok {
		if kind != kindPrompt && kind != kindSnippet {
			return nil, invalid("Invalid kind")
		}
		db = db.Where("kind = ?", kind)
	}
	if typ, ok := r.http.GetQuery("promptType"); ok {
		if typ != "text" && typ != "chat" {
			return nil, invalid("Invalid promptType")
		}
		db = db.Where("prompt_type = ?", typ)
	}
	if q := r.http.Query("query"); q != "" {
		if utf8.RuneCountInString(q) > 128 {
			return nil, invalid("query exceeds 128 characters")
		}
		q = "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(q) + "%"
		db = db.Where("(name ILIKE ? ESCAPE '!' OR description ILIKE ? ESCAPE '!')", q, q)
	}
	switch r.http.Query("includeArchived") {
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
	out := listResponse[assetResponse]{Items: make([]assetResponse, 0, len(rows))}
	if len(rows) > p.Limit {
		rows = rows[:p.Limit]
		out.NextCursor = rows[len(rows)-1].ID.String()
	}
	for i := range rows {
		out.Items = append(out.Items, assetView(&rows[i]))
	}
	return out, nil
}

func (s *Controller) getAsset(r *request) (any, error) { return assetView(r.asset), nil }

func (s *Controller) updateAsset(r *request) (any, error) {
	var input struct {
		Name             *string            `json:"name"`
		Description      *string            `json:"description"`
		Labels           *map[string]string `json:"labels"`
		ProdRequireAdmin *bool              `json:"prodRequireAdmin"`
		ProdRequireEval  *bool              `json:"prodRequireEval"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	if input.ProdRequireEval != nil && *input.ProdRequireEval {
		return nil, failure(400, "FeatureNotEnabled", "Production evaluation requirement is unavailable in M1")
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

func (s *Controller) archiveAsset(r *request) (any, error) {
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
			return failure(409, "ReleaseOperationPending", "An asset operation is in progress")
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
		row, err = table.GetPromptAsset(r.ctx, conn, r.identity.TenantID, &r.identity.ProjectID, r.asset.ID)
		if err != nil || row.ArchivedAt != nil {
			return err
		}
		var inflight table.PromptReleaseAudit
		err = conn.Where("asset_id = ? AND status = 'pending'", row.ID).Take(&inflight).Error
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
			return failure(503, "ArtifactStoreUnavailable", "Artifact Store did not confirm archival")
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
