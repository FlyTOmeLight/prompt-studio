package promptv1

import (
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
)

// DraftPath identifies a draft of the selected asset.
type DraftPath struct {
	AssetPath

	// DraftID is the upstream draft identifier.
	DraftID string `json:"-" uri:"draftID" form:"-" binding:"required,max=64"`
}

// DraftSource holds the editable content for the selected asset kind.
type DraftSource struct {
	// PromptSource contains editable source for a prompt.
	PromptSource *promptspec.PromptSourcePayload `json:"promptSource,omitempty"`

	// SnippetSource contains editable source for a snippet.
	SnippetSource *promptspec.SnippetSourcePayload `json:"snippetSource,omitempty"`
}

// DraftSummary describes a draft without its source.
type DraftSummary struct {
	// DraftID is the upstream draft identifier.
	DraftID string `json:"draftID"`

	// Revision is the revision used for optimistic concurrency.
	Revision int64 `json:"revision"`

	// CreatedBy identifies the actor who first created the draft.
	CreatedBy string `json:"createdBy,omitempty"`

	// UpdatedAt records when the current draft revision was written.
	UpdatedAt time.Time `json:"updatedAt"`
}

// DraftResponse contains a draft and its editable source.
type DraftResponse struct {
	DraftSummary
	DraftSource

	// AssetID is the Prompt Studio asset ID.
	AssetID string `json:"assetID"`

	// Kind identifies a prompt or snippet.
	Kind AssetKind `json:"kind" enums:"prompt,snippet"`
}

// CreateDraftRequest initializes a draft from source or a published version.
type CreateDraftRequest struct {
	DraftSource

	// SourceVersionNumber copies the source from a published version of this asset.
	SourceVersionNumber *int64 `json:"sourceVersionNumber" binding:"omitempty,gte=1"`
}

// UpdateDraftRequest replaces draft source if the revision matches.
type UpdateDraftRequest struct {
	DraftSource

	// ExpectedRevision is the revision the caller is editing.
	ExpectedRevision int64 `json:"expectedRevision" binding:"required,min=1"`
}

// DeleteDraftRequest deletes a draft if the revision matches.
type DeleteDraftRequest struct {
	DraftPath

	// ExpectedRevision is the positive draft revision from the query string.
	ExpectedRevision string `json:"-" form:"expectedRevision" uri:"-" binding:"required"`
}

// ListDraftsRequest pages the drafts of an asset.
type ListDraftsRequest struct {
	AssetPath
	PageQuery
}

// ListDraftsResponse contains one page of DraftSummary records.
type ListDraftsResponse struct {
	// Items contains the records on this page.
	Items []DraftSummary `json:"items"`

	// NextCursor continues the list when there are more records.
	NextCursor string `json:"nextCursor,omitempty"`
}
