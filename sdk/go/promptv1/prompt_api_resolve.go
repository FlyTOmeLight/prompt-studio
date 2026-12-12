package promptv1

import (
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
)

// ResolveRequest selects an immutable version number or an environment alias in the SDK.
type ResolveRequest struct {
	TenantID      string       `json:"-"`                                                                       // TenantID is the Forge tenant ID.
	ProjectID     string       `json:"-"`                                                                       // ProjectID is the Forge project ID; empty selects tenant-scoped prompts.
	AssetID       string       `json:"-"`                                                                       // AssetID is the Prompt Studio asset ID.
	Alias         ReleaseAlias `json:"alias,omitempty" swaggertype:"string" enums:"staging,preview,production"` // Alias selects staging, preview or production instead of a fixed version.
	VersionNumber int64        `json:"versionNumber,omitempty"`                                                 // VersionNumber selects an immutable version instead of a release alias.
}

// ProjectVersion contains the immutable compiled content of a prompt or snippet version.
type ProjectVersion struct {
	AssetID        string                            `json:"assetID"`                     // AssetID is the Prompt Studio asset ID.
	Kind           AssetKind                         `json:"kind" enums:"prompt,snippet"` // Kind identifies a prompt or snippet.
	VersionID      string                            `json:"versionID"`                   // VersionID is the immutable version ID in Artifact Store.
	Number         int64                             `json:"number"`                      // Number is the positive sequence number assigned at publication.
	VersionURI     string                            `json:"versionURI"`                  // VersionURI locates the immutable version in Artifact Store.
	PromptPayload  *promptspec.PromptVersionPayload  `json:"promptPayload,omitempty"`     // PromptPayload contains the compiled prompt when kind is prompt.
	SnippetPayload *promptspec.SnippetVersionPayload `json:"snippetPayload,omitempty"`    // SnippetPayload contains the compiled snippet when kind is snippet.
	CreatedBy      string                            `json:"createdBy,omitempty"`         // CreatedBy identifies the actor who published the version.
	PublishedAt    time.Time                         `json:"publishedAt"`                 // PublishedAt records when the immutable version was published.
}

// ResolveResponse contains the resolved version and per-call cache and fallback information.
type ResolveResponse struct {
	ProjectVersion
	CacheHit     bool `json:"-"` // CacheHit reports whether the SDK served a cached version.
	FallbackUsed bool `json:"-"` // FallbackUsed reports whether the SDK rendered the caller-supplied fallback.
}

// VersionSelector selects a prompt by version number or alias.
type VersionSelector struct {
	VersionNumber *int64        `json:"versionNumber"`                                                 // VersionNumber selects an immutable version. Omit when alias is supplied.
	Alias         *ReleaseAlias `json:"alias" swaggertype:"string" enums:"staging,preview,production"` // Alias selects staging, preview or production. Omit when versionNumber is supplied.
}

// ResolveQuery selects a prompt version with the GET resolve route.
type ResolveQuery struct {
	AssetPath
	Aliases  []ReleaseAlias `json:"-" form:"alias" uri:"-"`   // Aliases holds alias query values so duplicate selectors can be rejected.
	Versions []string       `json:"-" form:"version" uri:"-"` // Versions holds version query values as positive decimal numbers.
}
