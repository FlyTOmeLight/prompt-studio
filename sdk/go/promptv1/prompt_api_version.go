package promptv1

import (
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
)

// VersionPath identifies an immutable version by its sequence number.
type VersionPath struct {
	AssetPath

	// Number is the positive version number in the route.
	Number string `json:"-" uri:"number" form:"-" binding:"required"`
}

// ListVersionsRequest pages the published versions of an asset.
type ListVersionsRequest struct {
	AssetPath
	PageQuery
}

// VersionSummary describes a published version without its payload.
type VersionSummary struct {
	// VersionID is the immutable version ID in Artifact Store.
	VersionID string `json:"versionID"`

	// Number is the positive sequence number assigned at publication.
	Number int64 `json:"number"`

	// VersionURI locates the immutable version in Artifact Store.
	VersionURI string `json:"versionURI"`

	// CommitMessage is the optional description of the published change.
	CommitMessage string `json:"commitMessage,omitempty"`

	// CreatedBy identifies the actor who published the version.
	CreatedBy string `json:"createdBy,omitempty"`

	// PublishedAt records when the immutable version was published.
	PublishedAt time.Time `json:"publishedAt"`
}

// ListVersionsResponse contains one page of VersionSummary records.
type ListVersionsResponse struct {
	// Items contains the records on this page.
	Items []VersionSummary `json:"items"`

	// NextCursor continues the list when there are more records.
	NextCursor string `json:"nextCursor,omitempty"`
}

// PublishVersionRequest selects one draft revision or inline source to publish.
type PublishVersionRequest struct {
	DraftSource

	// DraftID is the upstream draft identifier.
	DraftID string `json:"draftID"`

	// ExpectedDraftRevision selects the exact draft revision to publish.
	ExpectedDraftRevision *int64 `json:"expectedDraftRevision"`

	// CommitMessage is the optional description of the published change.
	CommitMessage string `json:"commitMessage" binding:"max=512"`

	// DeleteDraftAfterPublish requests cleanup of the published draft revision. The HTTP default is true.
	DeleteDraftAfterPublish bool `json:"deleteDraftAfterPublish" default:"true"`
}

// PublishVersionResponse contains the immutable version and the draft cleanup result.
type PublishVersionResponse struct {
	Version ProjectVersion `json:"version"`

	// DraftRetained reports whether the source draft was kept after publication.
	DraftRetained bool `json:"draftRetained"`

	// DraftRetainedReason describes why the published draft remains available.
	DraftRetainedReason DraftRetainedReason `json:"draftRetainedReason,omitempty" enums:"DeleteNotRequested,DraftRevisionConflict,DraftDeletionFailed"`
}

// RenderRequest selects a draft, version or alias and supplies template inputs.
type RenderRequest struct {
	VersionSelector

	// DraftID selects an editable draft to compile and render.
	DraftID *string `json:"draftID"`

	// Variables provides values for template variables.
	Variables map[string]any `json:"variables"`

	// Placeholders provides message sequences for chat placeholders.
	Placeholders map[string][]promptspec.RenderedMessage `json:"placeholders"`
}

// RenderResponse contains the rendered prompt and its input manifest.
type RenderResponse struct {
	// PromptType is text or chat for prompt assets.
	PromptType promptspec.PromptType `json:"promptType" enums:"text,chat"`

	// SystemPrompt contains the rendered text for a text prompt.
	SystemPrompt *string `json:"systemPrompt,omitempty"`

	// Messages contains the rendered messages for a chat prompt.
	Messages *[]promptspec.RenderedMessage `json:"messages,omitempty"`

	// OutputSchema describes the expected shape of a chat result, when configured.
	OutputSchema map[string]any `json:"outputSchema,omitempty"`

	// VariablesDigest identifies the input variables used for rendering.
	VariablesDigest string `json:"variablesDigest"`

	// Manifest records the inputs and dependencies used for rendering.
	Manifest promptspec.RenderManifest `json:"manifest"`
}
