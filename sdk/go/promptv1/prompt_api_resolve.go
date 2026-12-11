package promptv1

import (
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
)

// ResolveRequest selects an immutable version number or an environment alias in the SDK.
type ResolveRequest struct {
	// TenantID is the Forge tenant ID.
	TenantID string `json:"-"`

	// ProjectID is the Forge project ID. Leave it empty for a tenant-scoped prompt.
	ProjectID string `json:"-"`

	// AssetID is the Prompt Studio asset ID.
	AssetID string `json:"-"`

	// Alias selects staging, preview or production instead of a fixed version.
	Alias ReleaseAlias `json:"alias,omitempty" enums:"staging,preview,production"`

	// VersionNumber selects an immutable version instead of a release alias.
	VersionNumber int64 `json:"versionNumber,omitempty"`
}

// ProjectVersion contains the immutable compiled content of a prompt or snippet version.
type ProjectVersion struct {
	// AssetID is the Prompt Studio asset ID.
	AssetID string `json:"assetID"`

	// Kind identifies a prompt or snippet.
	Kind AssetKind `json:"kind" enums:"prompt,snippet"`

	// VersionID is the immutable version ID in Artifact Store.
	VersionID string `json:"versionID"`

	// Number is the positive sequence number assigned at publication.
	Number int64 `json:"number"`

	// VersionURI locates the immutable version in Artifact Store.
	VersionURI string `json:"versionURI"`

	// PromptPayload contains the compiled prompt when the asset kind is prompt.
	PromptPayload *promptspec.PromptVersionPayload `json:"promptPayload,omitempty"`

	// SnippetPayload contains the compiled snippet when the asset kind is snippet.
	SnippetPayload *promptspec.SnippetVersionPayload `json:"snippetPayload,omitempty"`

	// CreatedBy identifies the actor who published the version.
	CreatedBy string `json:"createdBy,omitempty"`

	// PublishedAt records when the immutable version was published.
	PublishedAt time.Time `json:"publishedAt"`
}

// ResolveResponse contains the resolved version and per-call cache and fallback information.
type ResolveResponse struct {
	ProjectVersion

	// CacheHit reports whether the SDK served a cached version.
	CacheHit bool `json:"-"`

	// FallbackUsed reports whether the SDK rendered the caller-supplied fallback.
	FallbackUsed bool `json:"-"`
}

// VersionSelector selects a prompt by version number or alias.
type VersionSelector struct {
	// VersionNumber selects an immutable version. Omit when alias is supplied.
	VersionNumber *int64 `json:"versionNumber"`

	// Alias selects staging, preview or production. Omit when versionNumber is supplied.
	Alias *ReleaseAlias `json:"alias" enums:"staging,preview,production"`
}

// ResolveQuery selects a prompt version with the GET resolve route.
type ResolveQuery struct {
	AssetPath

	// Aliases holds alias query values and allows duplicate selectors to be rejected.
	Aliases []ReleaseAlias `json:"-" form:"alias" uri:"-"`

	// Versions holds version query values as positive decimal numbers.
	Versions []string `json:"-" form:"version" uri:"-"`
}
