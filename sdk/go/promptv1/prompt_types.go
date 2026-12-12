// Package promptv1 provides Prompt Studio's public HTTP contracts and resolve client.
package promptv1

// HeaderIdempotencyKey identifies a retryable mutation within the same actor and route.
const HeaderIdempotencyKey = "Idempotency-Key"

// AssetKind identifies the content stored by a Prompt Studio asset.
type AssetKind string

// ReleaseAlias identifies an environment that can point to a published prompt version.
type ReleaseAlias string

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

// ReleaseStatus records the confirmed state of an alias transition.
type ReleaseStatus string

// DraftRetainedReason explains why a draft still exists after publication.
type DraftRetainedReason string

const (
	AssetKindPrompt  AssetKind = "prompt"  // AssetKindPrompt identifies a text or chat prompt.
	AssetKindSnippet AssetKind = "snippet" // AssetKindSnippet identifies a reusable snippet.

	AliasStaging    ReleaseAlias = "staging"    // AliasStaging identifies the staging environment.
	AliasPreview    ReleaseAlias = "preview"    // AliasPreview identifies the preview environment.
	AliasProduction ReleaseAlias = "production" // AliasProduction identifies the production environment.

	ReleaseActionPromote  ReleaseAction = "promote"  // ReleaseActionPromote moves an alias to a selected version.
	ReleaseActionRollback ReleaseAction = "rollback" // ReleaseActionRollback restores an alias to a selected version after a release.

	ReleaseStatusPending   ReleaseStatus = "pending"   // ReleaseStatusPending indicates a transition awaiting a confirmed outcome.
	ReleaseStatusSucceeded ReleaseStatus = "succeeded" // ReleaseStatusSucceeded indicates that the transition was confirmed.
	ReleaseStatusFailed    ReleaseStatus = "failed"    // ReleaseStatusFailed indicates that the transition was confirmed unsuccessful.
	ReleaseStatusUnknown   ReleaseStatus = "unknown"   // ReleaseStatusUnknown indicates an unconfirmed outcome that needs manual resolution.

	DraftRetainedDeleteNotRequested DraftRetainedReason = "DeleteNotRequested"    // DraftRetainedDeleteNotRequested indicates that the caller chose to keep the draft.
	DraftRetainedRevisionConflict   DraftRetainedReason = "DraftRevisionConflict" // DraftRetainedRevisionConflict indicates that the draft revision changed before cleanup.
	DraftRetainedDeletionFailed     DraftRetainedReason = "DraftDeletionFailed"   // DraftRetainedDeletionFailed indicates that draft cleanup did not complete.
)
