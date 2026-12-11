package promptv1

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// ProjectPath selects a Forge tenant and project.
type ProjectPath struct {
	// TenantID is the Forge tenant ID.
	TenantID string `json:"-" uri:"tid" form:"-" binding:"required"`

	// ProjectID is the Forge project ID.
	ProjectID string `json:"-" uri:"pid" form:"-" binding:"required"`
}

// AssetPath identifies an asset within a project.
type AssetPath struct {
	ProjectPath

	// AssetID is the Prompt Studio UUID.
	AssetID string `json:"-" uri:"id" form:"-" binding:"required"`
}

// PageQuery controls cursor pagination.
type PageQuery struct {
	// Limit is the maximum page size.
	Limit int `json:"-" form:"limit" uri:"-" binding:"min=1,max=100" default:"20"`

	// Cursor resumes a list using a cursor previously returned by the same query.
	Cursor string `json:"-" form:"cursor" uri:"-"`
}

// CreateAssetRequest creates a prompt or snippet.
type CreateAssetRequest struct {
	// Kind is prompt or snippet.
	Kind string `json:"kind" binding:"required,oneof=prompt snippet"`

	// PromptType is text or chat for prompts and must be omitted for snippets.
	PromptType json.RawMessage `json:"promptType,omitempty" swaggertype:"string" enums:"text,chat"`

	// Name is unique by kind in the project, case-insensitively.
	Name string `json:"name" binding:"required,max=128"`

	// Description describes how the asset is used.
	Description string `json:"description" binding:"max=1024"`

	// ProdRequireAdmin requires project manage access for production releases.
	ProdRequireAdmin bool `json:"prodRequireAdmin"`

	// Labels are caller-defined metadata.
	Labels map[string]string `json:"labels"`
}

// ListAssetsRequest filters assets in a project.
type ListAssetsRequest struct {
	ProjectPath
	PageQuery

	// Kind filters to prompts or snippets.
	Kind *string `json:"-" form:"kind" uri:"-"`

	// PromptType filters to text or chat prompts.
	PromptType *string `json:"-" form:"promptType" uri:"-"`

	// Query matches a substring in the name or description.
	Query string `json:"-" form:"query" uri:"-" binding:"max=128"`

	// IncludeArchived is true or false and defaults to false.
	IncludeArchived string `json:"-" form:"includeArchived" uri:"-"`
}

// UpdateAssetRequest changes the supplied fields and preserves omitted values.
type UpdateAssetRequest struct {
	// Name replaces the current name.
	Name *string `json:"name" binding:"omitempty,max=128"`

	// Description replaces the current description.
	Description *string `json:"description" binding:"omitempty,max=1024"`

	// Labels replace the current labels.
	Labels *map[string]string `json:"labels"`

	// ProdRequireAdmin changes the production release permission requirement.
	ProdRequireAdmin *bool `json:"prodRequireAdmin"`

	// ProdRequireEval can be disabled. Enabling it is unavailable in M1.
	ProdRequireEval *bool `json:"prodRequireEval"`
}

// AssetResponse describes a project's prompt or snippet.
type AssetResponse struct {
	// ID is the unique identifier of this record.
	ID uuid.UUID `json:"id"`

	// TenantID is the Forge tenant ID.
	TenantID string `json:"tenantID"`

	// ProjectID is the Forge project ID.
	ProjectID *string `json:"projectID"`

	// Kind identifies a prompt or snippet.
	Kind string `json:"kind"`

	// PromptType is text or chat for prompt assets.
	PromptType *string `json:"promptType"`

	// Name is the human-readable asset name.
	Name string `json:"name"`

	// Description describes how the asset is used.
	Description string `json:"description"`

	// ArtifactID is the associated Artifact Store ID.
	ArtifactID string `json:"artifactID"`

	// ArtifactURI locates the upstream asset in Artifact Store.
	ArtifactURI string `json:"artifactURI"`

	// LatestVersion is the latest published version recorded locally; zero indicates no published version.
	LatestVersion int64 `json:"latestVersion"`

	// ProdRequireAdmin requires project manage access for production releases.
	ProdRequireAdmin bool `json:"prodRequireAdmin"`

	// ProdRequireEval records whether production releases require a successful evaluation.
	ProdRequireEval bool `json:"prodRequireEval"`

	// Labels contains caller-defined metadata.
	Labels map[string]string `json:"labels"`

	// ArchivedAt records when the upstream asset was archived.
	ArchivedAt *time.Time `json:"archivedAt"`

	// CreatedAt records when the record was created.
	CreatedAt time.Time `json:"createdAt"`

	// UpdatedAt records the last update time.
	UpdatedAt time.Time `json:"updatedAt"`
}

// ListAssetsResponse contains one page of AssetResponse records.
type ListAssetsResponse struct {
	// Items contains the records on this page.
	Items []AssetResponse `json:"items"`

	// NextCursor continues the list when there are more records.
	NextCursor string `json:"nextCursor,omitempty"`
}

// Dependent identifies a published prompt version that uses a snippet.
type Dependent struct {
	// ProjectID is the Forge project ID.
	ProjectID string `json:"projectID"`

	// PromptAssetID is the Prompt Studio ID of the referencing prompt.
	PromptAssetID uuid.UUID `json:"promptAssetID"`

	// PromptName is the name of the referencing prompt.
	PromptName string `json:"promptName"`

	// PromptVersion is the published sequence number of the referencing prompt.
	PromptVersion int64 `json:"promptVersion"`

	// Aliases lists release aliases that point to the referencing prompt version.
	Aliases []string `json:"aliases"`

	// SnippetAlias is the name used for the snippet within the prompt.
	SnippetAlias string `json:"snippetAlias"`

	// SnippetVersionURI identifies the immutable snippet version used at publication.
	SnippetVersionURI string `json:"snippetVersionURI"`
}

// DependentsResponse groups snippet references by whether an alias targets the prompt version.
type DependentsResponse struct {
	// ActiveItems contains references from versions targeted by at least one alias.
	ActiveItems []Dependent `json:"activeItems"`

	// HistoricalItems contains references from other published versions.
	HistoricalItems []Dependent `json:"historicalItems"`
}
