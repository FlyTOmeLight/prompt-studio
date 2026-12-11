package table

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// PromptDependency records the exact snippet version used by a published prompt.
type PromptDependency struct {
	// TenantID is the Forge tenant ID.
	TenantID string `gorm:"type:text;not null;uniqueIndex:uk_prompt_dependencies_alias,priority:1;index:idx_prompt_dependencies_snippet,priority:1"`

	// PromptAssetID is the Prompt Studio ID of the referencing prompt.
	PromptAssetID uuid.UUID `gorm:"type:uuid;not null;uniqueIndex:uk_prompt_dependencies_alias,priority:2"`

	// PromptVersion is the published sequence number of the referencing prompt.
	PromptVersion int64 `gorm:"not null;uniqueIndex:uk_prompt_dependencies_alias,priority:3"`

	// SnippetAssetID identifies the referenced snippet within Prompt Studio.
	SnippetAssetID uuid.UUID `gorm:"type:uuid;not null;index:idx_prompt_dependencies_snippet,priority:2"`

	// SnippetAlias is the name used for the snippet within the prompt.
	SnippetAlias string `gorm:"type:text;not null;uniqueIndex:uk_prompt_dependencies_alias,priority:4"`

	// SnippetVersionURI identifies the immutable snippet version used at publication.
	SnippetVersionURI string `gorm:"type:text;not null"`

	// CreatedAt records when the record was created.
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
}

// TableName returns the PostgreSQL table name.
func (PromptDependency) TableName() string { return "prompt_dependencies" }

// DependenciesBySnippet builds a tenant-scoped reverse lookup. Callers must
// restrict the joined prompt assets to projects the actor can read.
func DependenciesBySnippet(db *gorm.DB, tenantID string, snippetAssetID uuid.UUID) *gorm.DB {
	return db.Model(&PromptDependency{}).
		Where("prompt_dependencies.tenant_id = ? AND prompt_dependencies.snippet_asset_id = ?", tenantID, snippetAssetID)
}
