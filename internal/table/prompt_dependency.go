package table

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type PromptDependency struct {
	TenantID          string    `gorm:"type:text;not null;uniqueIndex:uk_prompt_dependencies_alias,priority:1;index:idx_prompt_dependencies_snippet,priority:1"`
	PromptAssetID     uuid.UUID `gorm:"type:uuid;not null;uniqueIndex:uk_prompt_dependencies_alias,priority:2"`
	PromptVersion     int64     `gorm:"not null;uniqueIndex:uk_prompt_dependencies_alias,priority:3"`
	SnippetAssetID    uuid.UUID `gorm:"type:uuid;not null;index:idx_prompt_dependencies_snippet,priority:2"`
	SnippetAlias      string    `gorm:"type:text;not null;uniqueIndex:uk_prompt_dependencies_alias,priority:4"`
	SnippetVersionURI string    `gorm:"type:text;not null"`
	CreatedAt         time.Time `gorm:"type:timestamptz;not null"`
}

func (PromptDependency) TableName() string { return "prompt_dependencies" }

// DependenciesBySnippet builds a tenant-scoped reverse lookup. Callers must
// restrict the joined prompt assets to projects the actor can read.
func DependenciesBySnippet(db *gorm.DB, tenantID string, snippetAssetID uuid.UUID) *gorm.DB {
	return db.Model(&PromptDependency{}).
		Where("prompt_dependencies.tenant_id = ? AND prompt_dependencies.snippet_asset_id = ?", tenantID, snippetAssetID)
}
