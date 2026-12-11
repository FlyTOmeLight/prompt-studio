// Package promptv1 provides Prompt Studio's public HTTP contracts and resolve client.
package promptv1

// HeaderIdempotencyKey identifies a retryable mutation within the same actor and route.
const HeaderIdempotencyKey = "Idempotency-Key"

// AssetKind identifies the content stored by a Prompt Studio asset.
type AssetKind string

const (
	// AssetKindPrompt identifies a text or chat prompt.
	AssetKindPrompt AssetKind = "prompt"

	// AssetKindSnippet identifies a reusable snippet.
	AssetKindSnippet AssetKind = "snippet"
)

// ReleaseAlias identifies an environment that can point to a published prompt version.
type ReleaseAlias string

const (
	// AliasStaging identifies the staging environment.
	AliasStaging ReleaseAlias = "staging"

	// AliasPreview identifies the preview environment.
	AliasPreview ReleaseAlias = "preview"

	// AliasProduction identifies the production environment.
	AliasProduction ReleaseAlias = "production"
)

// Valid reports whether a is a supported release alias.
func (a ReleaseAlias) Valid() bool {
	return a == AliasStaging || a == AliasPreview || a == AliasProduction
}

// ReleaseAliases returns the supported aliases in API listing order.
func ReleaseAliases() []ReleaseAlias {
	return []ReleaseAlias{AliasStaging, AliasPreview, AliasProduction}
}

// ReleaseAction describes how a release changes an alias target.
type ReleaseAction string

const (
	// ReleaseActionPromote moves an alias to a selected version.
	ReleaseActionPromote ReleaseAction = "promote"

	// ReleaseActionRollback restores an alias to a selected version after a release.
	ReleaseActionRollback ReleaseAction = "rollback"
)

// ReleaseStatus records the confirmed state of an alias transition.
type ReleaseStatus string

const (
	// ReleaseStatusPending indicates a transition awaiting a confirmed outcome.
	ReleaseStatusPending ReleaseStatus = "pending"

	// ReleaseStatusSucceeded indicates that the transition was confirmed.
	ReleaseStatusSucceeded ReleaseStatus = "succeeded"

	// ReleaseStatusFailed indicates that the transition was confirmed unsuccessful.
	ReleaseStatusFailed ReleaseStatus = "failed"

	// ReleaseStatusUnknown indicates an unconfirmed outcome that needs manual resolution.
	ReleaseStatusUnknown ReleaseStatus = "unknown"
)

// DraftRetainedReason explains why a draft still exists after publication.
type DraftRetainedReason string

const (
	// DraftRetainedDeleteNotRequested indicates that the caller chose to keep the draft.
	DraftRetainedDeleteNotRequested DraftRetainedReason = "DeleteNotRequested"

	// DraftRetainedRevisionConflict indicates that the draft revision changed before cleanup.
	DraftRetainedRevisionConflict DraftRetainedReason = "DraftRevisionConflict"

	// DraftRetainedDeletionFailed indicates that draft cleanup did not complete.
	DraftRetainedDeletionFailed DraftRetainedReason = "DraftDeletionFailed"
)
