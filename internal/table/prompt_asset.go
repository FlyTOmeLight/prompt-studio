package table

import (
	"context"
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

const (
	// PromptAssetTenantNameIndex enforces unique names by tenant and kind for tenant-shared assets.
	PromptAssetTenantNameIndex = "CREATE UNIQUE INDEX IF NOT EXISTS uk_prompt_assets_tenant_name ON prompt_assets (tenant_id, kind, LOWER(name)) WHERE project_id IS NULL"

	// PromptAssetProjectNameIndex enforces unique names by project and kind.
	PromptAssetProjectNameIndex = "CREATE UNIQUE INDEX IF NOT EXISTS uk_prompt_assets_project_name ON prompt_assets (tenant_id, project_id, kind, LOWER(name)) WHERE project_id IS NOT NULL"
)

// PromptAsset stores project or tenant-shared metadata for an upstream prompt or snippet.
type PromptAsset struct {
	// ID is the unique identifier of this record.
	ID uuid.UUID `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`

	// TenantID is the Forge tenant ID.
	TenantID string `gorm:"type:text;not null"`

	// ProjectID selects the project; nil identifies a tenant-shared asset.
	ProjectID *string `gorm:"type:text"`

	// Kind identifies a prompt or snippet.
	Kind promptv1.AssetKind `gorm:"type:text;not null"`

	// PromptType is text or chat for prompt assets.
	PromptType *promptspec.PromptType `gorm:"type:text"`

	// Name is the human-readable asset name.
	Name string `gorm:"type:text;not null"`

	// Description describes how the asset is used.
	Description string `gorm:"type:text;not null;default:''"`

	// ArtifactID is the associated Artifact Store ID.
	ArtifactID string `gorm:"type:text;not null;uniqueIndex:uk_prompt_assets_artifact_id"`

	// LatestVersion is the latest published version recorded locally; zero indicates no published version.
	LatestVersion int64 `gorm:"not null;default:0"`

	// ProdRequireAdmin requires manage access in the asset scope for production releases.
	ProdRequireAdmin bool `gorm:"not null;default:false"`

	// ProdRequireEval records whether production releases require a successful evaluation.
	ProdRequireEval bool `gorm:"not null;default:false"`

	// LabelsJSON stores caller-defined labels as JSONB.
	LabelsJSON map[string]string `gorm:"type:jsonb;serializer:json;not null;default:'{}'"`

	// ArchivedAt records when the upstream asset was archived.
	ArchivedAt *time.Time `gorm:"type:timestamptz"`

	// CreatedAt records when the record was created.
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`

	// UpdatedAt records the last update time.
	UpdatedAt time.Time `gorm:"type:timestamptz;not null"`
}

// TableName returns the PostgreSQL table name.
func (PromptAsset) TableName() string { return "prompt_assets" }

// GetPromptAsset loads the asset in the exact scope. A nil project selects tenant-shared assets.
func GetPromptAsset(
	ctx context.Context,
	db *gorm.DB,
	tenantID string,
	projectID *string,
	id uuid.UUID,
) (*PromptAsset, error) {
	query := ScopePromptAssets(db.WithContext(ctx), tenantID, projectID)
	var asset PromptAsset
	if err := query.Take(&asset, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &asset, nil
}

// ScopePromptAssets restricts an asset query to one tenant or project.
func ScopePromptAssets(db *gorm.DB, tenantID string, projectID *string) *gorm.DB {
	query := db.Where("tenant_id = ?", tenantID)
	if projectID == nil {
		return query.Where("project_id IS NULL")
	}
	return query.Where("project_id = ?", *projectID)
}
