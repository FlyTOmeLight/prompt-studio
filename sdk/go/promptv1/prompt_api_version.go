package promptv1

import (
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
)

// VersionPath identifies an immutable version by its sequence number.
type VersionPath struct {
	AssetPath
	Number string `json:"-" uri:"number" form:"-" binding:"required"` // Number is the positive version number in the route.
}

// ListVersionsRequest pages the published versions of an asset.
type ListVersionsRequest struct {
	AssetPath
	PageQuery
}

// VersionSummary describes a published version without its payload.
type VersionSummary struct {
	VersionID     string    `json:"versionID"`               // VersionID is the immutable version ID in Artifact Store.
	Number        int64     `json:"number"`                  // Number is the positive sequence number assigned at publication.
	VersionURI    string    `json:"versionURI"`              // VersionURI locates the immutable version in Artifact Store.
	CommitMessage string    `json:"commitMessage,omitempty"` // CommitMessage is the optional description of the published change.
	CreatedBy     string    `json:"createdBy,omitempty"`     // CreatedBy identifies the actor who published the version.
	PublishedAt   time.Time `json:"publishedAt"`             // PublishedAt records when the immutable version was published.
}

// ListVersionsResponse contains one page of VersionSummary records.
type ListVersionsResponse struct {
	Items      []VersionSummary `json:"items"`                // Items contains the records on this page.
	NextCursor string           `json:"nextCursor,omitempty"` // NextCursor continues the list when there are more records.
}

// PublishVersionRequest selects one draft revision or inline source to publish.
type PublishVersionRequest struct {
	DraftSource
	DraftID                 string `json:"draftID"`                                // DraftID is the upstream draft identifier.
	ExpectedDraftRevision   *int64 `json:"expectedDraftRevision"`                  // ExpectedDraftRevision selects the exact draft revision to publish.
	CommitMessage           string `json:"commitMessage" binding:"max=512"`        // CommitMessage is the optional description of the published change.
	DeleteDraftAfterPublish bool   `json:"deleteDraftAfterPublish" default:"true"` // DeleteDraftAfterPublish requests cleanup of the published draft revision.
}

// PublishVersionResponse contains the immutable version and the draft cleanup result.
type PublishVersionResponse struct {
	Version             ProjectVersion      `json:"version"`                                                                                            // Version is the published immutable version.
	DraftRetained       bool                `json:"draftRetained"`                                                                                      // DraftRetained reports whether the source draft was kept after publication.
	DraftRetainedReason DraftRetainedReason `json:"draftRetainedReason,omitempty" enums:"DeleteNotRequested,DraftRevisionConflict,DraftDeletionFailed"` // DraftRetainedReason describes why the published draft remains available.
}

// RenderRequest selects a draft, version or alias and supplies template inputs.
type RenderRequest struct {
	VersionSelector
	DraftID      *string                                 `json:"draftID"`      // DraftID selects an editable draft to compile and render.
	Variables    map[string]any                          `json:"variables"`    // Variables provides values for template variables.
	Placeholders map[string][]promptspec.RenderedMessage `json:"placeholders"` // Placeholders provides message sequences for chat placeholders.
}

// RenderResponse contains the rendered prompt and its input manifest.
type RenderResponse struct {
	PromptType      promptspec.PromptType         `json:"promptType" enums:"text,chat"` // PromptType is text or chat for prompt assets.
	SystemPrompt    *string                       `json:"systemPrompt,omitempty"`       // SystemPrompt contains the rendered text for a text prompt.
	Messages        *[]promptspec.RenderedMessage `json:"messages,omitempty"`           // Messages contains the rendered messages for a chat prompt.
	OutputSchema    map[string]any                `json:"outputSchema,omitempty"`       // OutputSchema describes the expected shape of a chat result, when configured.
	VariablesDigest string                        `json:"variablesDigest"`              // VariablesDigest identifies the input variables used for rendering.
	Manifest        promptspec.RenderManifest     `json:"manifest"`                     // Manifest records the inputs and dependencies used for rendering.
}
