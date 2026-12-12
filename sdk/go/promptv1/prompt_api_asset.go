package promptv1

import (
	"encoding/json"
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/google/uuid"
)

// AssetPath identifies an asset within the selected scope.
type AssetPath struct {
	AssetID string `json:"-" uri:"id" form:"-" binding:"required"`
}

// PageQuery controls cursor pagination.
type PageQuery struct {
	Limit  int    `json:"-" form:"limit" uri:"-" binding:"min=1,max=100" default:"20"` // Limit is the maximum page size.
	Cursor string `json:"-" form:"cursor" uri:"-"`                                     // Cursor resumes a list from a prior cursor.
}

// CreateAssetRequest creates a prompt or snippet.
type CreateAssetRequest struct {
	Kind             AssetKind         `json:"kind" binding:"required,oneof=prompt snippet"`                // Kind is prompt or snippet.
	PromptType       json.RawMessage   `json:"promptType,omitempty" swaggertype:"string" enums:"text,chat"` // PromptType is text or chat for prompts and omitted for snippets.
	Name             string            `json:"name" binding:"required,max=128"`                             // Name is unique by kind in the selected scope, case-insensitively.
	Description      string            `json:"description" binding:"max=1024"`                              // Description describes how the asset is used.
	ProdRequireEval  *bool             `json:"prodRequireEval,omitempty"`                                   // Requires manage access when supplied.
	ProdRequireAdmin bool              `json:"prodRequireAdmin"`                                            // ProdRequireAdmin requires manage access for production releases.
	Labels           map[string]string `json:"labels"`                                                      // Labels are caller-defined metadata.
}

// ListAssetsRequest filters assets in the selected scope.
type ListAssetsRequest struct {
	PageQuery
	Kind            *AssetKind             `json:"-" form:"kind" uri:"-"`                    // Kind filters to prompts or snippets.
	PromptType      *promptspec.PromptType `json:"-" form:"promptType" uri:"-"`              // PromptType filters to text or chat prompts.
	Query           string                 `json:"-" form:"query" uri:"-" binding:"max=128"` // Query matches a substring in the name or description.
	IncludeArchived string                 `json:"-" form:"includeArchived" uri:"-"`         // IncludeArchived is true or false and defaults to false.
}

// UpdateAssetRequest changes the supplied fields and preserves omitted values.
type UpdateAssetRequest struct {
	Name             *string            `json:"name" binding:"omitempty,max=128"`         // Name replaces the current name.
	Description      *string            `json:"description" binding:"omitempty,max=1024"` // Description replaces the current description.
	Labels           *map[string]string `json:"labels"`                                   // Labels replace the current labels.
	ProdRequireAdmin *bool              `json:"prodRequireAdmin"`                         // ProdRequireAdmin changes the production release permission requirement.
	ProdRequireEval  *bool              `json:"prodRequireEval"`                          // ProdRequireEval requires passing evaluation evidence for production promotion.
}

// AssetResponse describes a tenant- or project-scoped prompt or snippet.
type AssetResponse struct {
	ID               uuid.UUID              `json:"id"`                           // ID is the unique identifier of this record.
	TenantID         string                 `json:"tenantID"`                     // TenantID is the Forge tenant ID.
	ProjectID        *string                `json:"projectID,omitempty"`          // ProjectID is the Forge project ID, omitted for tenant-scoped assets.
	Kind             AssetKind              `json:"kind" enums:"prompt,snippet"`  // Kind identifies a prompt or snippet.
	PromptType       *promptspec.PromptType `json:"promptType" enums:"text,chat"` // PromptType is text or chat for prompt assets.
	Name             string                 `json:"name"`                         // Name is the human-readable asset name.
	Description      string                 `json:"description"`                  // Description describes how the asset is used.
	ArtifactID       string                 `json:"artifactID"`                   // ArtifactID is the associated Artifact Store ID.
	ArtifactURI      string                 `json:"artifactURI"`                  // ArtifactURI locates the upstream asset in Artifact Store.
	LatestVersion    int64                  `json:"latestVersion"`                // LatestVersion is the latest published version recorded locally; zero if unpublished.
	ProdRequireAdmin bool                   `json:"prodRequireAdmin"`             // ProdRequireAdmin requires manage access for production releases.
	ProdRequireEval  bool                   `json:"prodRequireEval"`              // ProdRequireEval records whether production releases require a successful evaluation.
	Labels           map[string]string      `json:"labels"`                       // Labels contains caller-defined metadata.
	ArchivedAt       *time.Time             `json:"archivedAt"`                   // ArchivedAt records when the upstream asset was archived.
	CreatedAt        time.Time              `json:"createdAt"`                    // CreatedAt records when the record was created.
	UpdatedAt        time.Time              `json:"updatedAt"`                    // UpdatedAt records the last update time.
}

// ListAssetsResponse contains one page of AssetResponse records.
type ListAssetsResponse struct {
	Items      []AssetResponse `json:"items"`                // Items contains the records on this page.
	NextCursor string          `json:"nextCursor,omitempty"` // NextCursor continues the list when there are more records.
}

// Dependent identifies a published prompt version that uses a snippet.
type Dependent struct {
	ProjectID         string         `json:"projectID,omitempty"`                        // ProjectID is the Forge project ID, omitted for tenant-scoped assets.
	PromptAssetID     uuid.UUID      `json:"promptAssetID"`                              // PromptAssetID is the Prompt Studio ID of the referencing prompt.
	PromptName        string         `json:"promptName"`                                 // PromptName is the name of the referencing prompt.
	PromptVersion     int64          `json:"promptVersion"`                              // PromptVersion is the published sequence number of the referencing prompt.
	Aliases           []ReleaseAlias `json:"aliases" enums:"staging,preview,production"` // Aliases lists release aliases pointing to the referencing prompt version.
	SnippetAlias      string         `json:"snippetAlias"`                               // SnippetAlias is the name used for the snippet within the prompt.
	SnippetVersionURI string         `json:"snippetVersionURI"`                          // SnippetVersionURI identifies the immutable snippet version used at publication.
}

// DependentsResponse groups snippet references by whether an alias targets the prompt version.
type DependentsResponse struct {
	ActiveItems     []Dependent `json:"activeItems"`     // ActiveItems contains references from versions targeted by at least one alias.
	HistoricalItems []Dependent `json:"historicalItems"` // HistoricalItems contains references from other published versions.
}
