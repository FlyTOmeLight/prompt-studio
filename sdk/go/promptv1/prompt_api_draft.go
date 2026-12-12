package promptv1

import (
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
)

// DraftPath identifies a draft of the selected asset.
type DraftPath struct {
	AssetPath
	DraftID string `json:"-" uri:"draftID" form:"-" binding:"required,max=64"` // DraftID is the upstream draft identifier.
}

// DraftSource holds the editable content for the selected asset kind.
type DraftSource struct {
	PromptSource  *promptspec.PromptSourcePayload  `json:"promptSource,omitempty"`  // PromptSource contains editable source for a prompt.
	SnippetSource *promptspec.SnippetSourcePayload `json:"snippetSource,omitempty"` // SnippetSource contains editable source for a snippet.
}

// DraftSummary describes a draft without its source.
type DraftSummary struct {
	DraftID   string    `json:"draftID"`             // DraftID is the upstream draft identifier.
	Revision  int64     `json:"revision"`            // Revision is the revision used for optimistic concurrency.
	CreatedBy string    `json:"createdBy,omitempty"` // CreatedBy identifies the actor who first created the draft.
	UpdatedAt time.Time `json:"updatedAt"`           // UpdatedAt records when the current draft revision was written.
}

// DraftResponse contains a draft and its editable source.
type DraftResponse struct {
	DraftSummary
	DraftSource
	AssetID string    `json:"assetID"`                     // AssetID is the Prompt Studio asset ID.
	Kind    AssetKind `json:"kind" enums:"prompt,snippet"` // Kind identifies a prompt or snippet.
}

// CreateDraftRequest initializes a draft from source or a published version.
type CreateDraftRequest struct {
	DraftSource
	SourceVersionNumber *int64 `json:"sourceVersionNumber" binding:"omitempty,gte=1"` // SourceVersionNumber copies source from a published version.
}

// UpdateDraftRequest replaces draft source if the revision matches.
type UpdateDraftRequest struct {
	DraftSource
	ExpectedRevision int64 `json:"expectedRevision" binding:"required,min=1"` // ExpectedRevision is the revision the caller is editing.
}

// DeleteDraftRequest deletes a draft if the revision matches.
type DeleteDraftRequest struct {
	DraftPath
	ExpectedRevision string `json:"-" form:"expectedRevision" uri:"-" binding:"required"` // ExpectedRevision is the positive draft revision from the query string.
}

// ListDraftsRequest pages the drafts of an asset.
type ListDraftsRequest struct {
	AssetPath
	PageQuery
}

// ListDraftsResponse contains one page of DraftSummary records.
type ListDraftsResponse struct {
	Items      []DraftSummary `json:"items"`                // Items contains the records on this page.
	NextCursor string         `json:"nextCursor,omitempty"` // NextCursor continues the list when there are more records.
}
