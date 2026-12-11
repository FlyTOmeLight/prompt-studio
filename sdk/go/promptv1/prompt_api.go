// Package promptv1 resolves and renders published Prompt Studio prompts.
package promptv1

import (
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
)

type ResolveRequest struct {
	TenantID      string `json:"-"`
	ProjectID     string `json:"-"`
	AssetID       string `json:"-"`
	Alias         string `json:"alias,omitempty"`
	VersionNumber int64  `json:"versionNumber,omitempty"`
}

type ProjectVersion struct {
	AssetID        string                            `json:"assetID"`
	Kind           string                            `json:"kind"`
	VersionID      string                            `json:"versionID"`
	Number         int64                             `json:"number"`
	VersionURI     string                            `json:"versionURI"`
	PromptPayload  *promptspec.PromptVersionPayload  `json:"promptPayload,omitempty"`
	SnippetPayload *promptspec.SnippetVersionPayload `json:"snippetPayload,omitempty"`
	CreatedBy      string                            `json:"createdBy,omitempty"`
	PublishedAt    time.Time                         `json:"publishedAt"`
}

type ResolveResponse struct {
	ProjectVersion
	CacheHit     bool `json:"-"`
	FallbackUsed bool `json:"-"`
}
