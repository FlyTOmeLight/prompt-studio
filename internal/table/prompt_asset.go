package table

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	PromptAssetTenantNameIndex  = "CREATE UNIQUE INDEX IF NOT EXISTS uk_prompt_assets_tenant_name ON prompt_assets (tenant_id, kind, LOWER(name)) WHERE project_id IS NULL"
	PromptAssetProjectNameIndex = "CREATE UNIQUE INDEX IF NOT EXISTS uk_prompt_assets_project_name ON prompt_assets (tenant_id, project_id, kind, LOWER(name)) WHERE project_id IS NOT NULL"
)

type PromptAsset struct {
	ID               uuid.UUID         `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	TenantID         string            `gorm:"type:text;not null"`
	ProjectID        *string           `gorm:"type:text"`
	Kind             string            `gorm:"type:text;not null"`
	PromptType       *string           `gorm:"type:text"`
	Name             string            `gorm:"type:text;not null"`
	Description      string            `gorm:"type:text;not null;default:''"`
	ArtifactID       string            `gorm:"type:text;not null;uniqueIndex:uk_prompt_assets_artifact_id"`
	LatestVersion    int64             `gorm:"not null;default:0"`
	ProdRequireAdmin bool              `gorm:"not null;default:false"`
	ProdRequireEval  bool              `gorm:"not null;default:false"`
	LabelsJSON       map[string]string `gorm:"type:jsonb;serializer:json;not null;default:'{}'"`
	ArchivedAt       *time.Time        `gorm:"type:timestamptz"`
	CreatedAt        time.Time         `gorm:"type:timestamptz;not null"`
	UpdatedAt        time.Time         `gorm:"type:timestamptz;not null"`
}

func (PromptAsset) TableName() string { return "prompt_assets" }

// GetPromptAsset loads the asset in the exact scope. A nil project selects tenant-shared assets.
func GetPromptAsset(
	ctx context.Context,
	db *gorm.DB,
	tenantID string,
	projectID *string,
	id uuid.UUID,
) (*PromptAsset, error) {
	query := db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id)
	if projectID == nil {
		query = query.Where("project_id IS NULL")
	} else {
		query = query.Where("project_id = ?", *projectID)
	}
	var asset PromptAsset
	if err := query.Take(&asset).Error; err != nil {
		return nil, err
	}
	return &asset, nil
}
