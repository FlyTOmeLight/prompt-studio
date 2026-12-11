package promptv1

import (
	"time"

	"github.com/FlyTOmeLight/server-go/apierr"
	"github.com/google/uuid"
)

// AliasPath selects an environment alias of a prompt asset.
type AliasPath struct {
	AssetPath

	// Alias is staging, preview or production.
	Alias ReleaseAlias `json:"-" uri:"alias" form:"-" binding:"required"`
}

// Alias describes the current target for an environment.
type Alias struct {
	// Alias identifies the staging, preview or production environment.
	Alias ReleaseAlias `json:"alias" enums:"staging,preview,production"`

	// Revision is the alias revision; zero indicates that it has never been set.
	Revision int64 `json:"revision"`

	// VersionNumber is the active published sequence number, if the alias is set.
	VersionNumber *int64 `json:"versionNumber"`

	// VersionID is the current immutable version ID, if the alias is set.
	VersionID *string `json:"versionID"`

	// VersionURI locates the current immutable version, if the alias is set.
	VersionURI *string `json:"versionURI"`

	// UpdatedAt records when Prompt Studio last confirmed a release to this alias.
	UpdatedAt *time.Time `json:"updatedAt"`
}

// ListAliasesResponse contains the environment aliases of a prompt.
type ListAliasesResponse struct {
	// Items contains staging, preview and production, in that order.
	Items []Alias `json:"items"`
}

// CompatibilityRequest selects the version to compare with the current alias.
type CompatibilityRequest struct {
	// TargetVersion is the published version number to check.
	TargetVersion int64 `json:"targetVersion" binding:"required,min=1"`
}

// CompatibilityIssue describes one contract change.
type CompatibilityIssue struct {
	// Code is the machine-readable compatibility diagnostic.
	Code string `json:"code"`

	// Field is the dotted path to the changed field.
	Field string `json:"field"`

	// Message describes the diagnostic in human-readable terms.
	Message string `json:"message"`
}

// CompatibilityResponse describes the impact of a proposed alias transition.
type CompatibilityResponse struct {
	// CurrentVersion is the alias target at the time of the check, if one exists.
	CurrentVersion *int64 `json:"currentVersion"`

	// TargetVersion is the candidate published version.
	TargetVersion int64 `json:"targetVersion"`

	// Compatible reports whether the target preserves the current contract.
	Compatible bool `json:"compatible"`

	// BreakingChanges lists changes that break the current contract.
	BreakingChanges []CompatibilityIssue `json:"breakingChanges"`

	// Warnings lists other changes callers may want to review.
	Warnings []CompatibilityIssue `json:"warnings"`
}

// CompatibilityDetails contains the diagnostics for a blocked release.
type CompatibilityDetails struct {
	// BreakingChanges contains schema changes that break the current contract.
	BreakingChanges []CompatibilityIssue `json:"breakingChanges"`

	// Warnings contains the other schema changes callers may want to review.
	Warnings []CompatibilityIssue `json:"warnings"`
}

// CompatibilityErrorResponse reports a production incompatibility.
type CompatibilityErrorResponse struct {
	apierr.Error

	// Details contains the compatibility diagnostics.
	Details CompatibilityDetails `json:"details"`
}

// ValidationErrorResponse reports invalid input and may identify a field.
type ValidationErrorResponse struct {
	apierr.Error

	// Details identifies the invalid field when the validator supplies a path.
	Details *ValidationDetails `json:"details,omitempty"`
}

// ValidationDetails identifies a field in the request payload.
type ValidationDetails struct {
	// Field is the dotted JSON field path.
	Field string `json:"field"`
}

// ReleaseRequest promotes a prompt alias.
type ReleaseRequest struct {
	// TargetVersion is the candidate published version.
	TargetVersion int64 `json:"targetVersion" binding:"required,min=1"`

	// Force bypasses the production compatibility check. When true, Reason is required.
	Force bool `json:"force"`

	// Reason records the justification supplied for the change.
	Reason string `json:"reason" binding:"max=512"`
}

// RollbackRequest rolls a prompt alias back to a published version.
type RollbackRequest struct {
	// TargetVersion is the published version to restore.
	TargetVersion int64 `json:"targetVersion" binding:"required,min=1"`

	// Force bypasses the production compatibility check.
	Force bool `json:"force"`

	// Reason is the nonblank justification for the rollback.
	Reason string `json:"reason" binding:"required,max=512"`
}

// ReleaseAudit is the durable record of one alias transition.
type ReleaseAudit struct {
	// ID is the unique identifier of this record.
	ID uuid.UUID `json:"id"`

	// TenantID is the Forge tenant ID.
	TenantID string `json:"tenantID"`

	// ProjectID is the Forge project ID, omitted for tenant-scoped assets.
	ProjectID string `json:"projectID,omitempty"`

	// AssetID is the Prompt Studio asset ID.
	AssetID uuid.UUID `json:"assetID"`

	// Alias identifies the staging, preview or production environment.
	Alias ReleaseAlias `json:"alias" enums:"staging,preview,production"`

	// Action is promote or rollback.
	Action ReleaseAction `json:"action" enums:"promote,rollback"`

	// Status is pending, succeeded, failed or unknown.
	Status ReleaseStatus `json:"status" enums:"pending,succeeded,failed,unknown"`

	// LeaseUntil is the deadline for a pending transition before reconciliation can inspect it.
	LeaseUntil *time.Time `json:"leaseUntil"`

	// FromVersion is the previous target version, if one existed.
	FromVersion *int64 `json:"fromVersion"`

	// FromAliasRevision is the alias revision read before the transition.
	FromAliasRevision int64 `json:"fromAliasRevision"`

	// ToVersion is the target version requested by the transition.
	ToVersion int64 `json:"toVersion"`

	// ToAliasRevision is the confirmed revision of the changed alias when known.
	ToAliasRevision *int64 `json:"toAliasRevision"`

	// Force records a request to bypass the production compatibility check.
	Force bool `json:"force"`

	// Reason records the justification supplied for the change.
	Reason string `json:"reason"`

	// ResolutionReason records the explanation for manual closure.
	ResolutionReason string `json:"resolutionReason,omitempty"`

	// ActorID identifies the verified actor who requested the transition.
	ActorID string `json:"actorID"`

	// RequestKey is the scoped idempotency key for this transition.
	RequestKey string `json:"requestKey"`

	// CreatedAt records when the record was created.
	CreatedAt time.Time `json:"createdAt"`

	// ResolvedAt records when the audit reached a terminal state.
	ResolvedAt *time.Time `json:"resolvedAt"`
}

// ListAuditsRequest filters and pages release audits of an asset.
type ListAuditsRequest struct {
	AssetPath
	PageQuery

	// Alias filters the list to one environment.
	Alias *ReleaseAlias `json:"-" form:"alias" uri:"-"`
}

// AuditPath identifies a release audit of a prompt.
type AuditPath struct {
	AssetPath

	// AuditID is the UUID of the release audit.
	AuditID string `json:"-" uri:"auditID" form:"-" binding:"required"`
}

// ResolveAuditRequest manually closes a release with an unknown outcome.
type ResolveAuditRequest struct {
	// ResolvedStatus is the verified terminal status, succeeded or failed.
	ResolvedStatus ReleaseStatus `json:"resolvedStatus" binding:"required,oneof=succeeded failed"`

	// ToAliasRevision is the observed alias revision, if known.
	ToAliasRevision *int64 `json:"toAliasRevision" binding:"omitempty,gte=0"`

	// Reason records how the operator determined the outcome.
	Reason string `json:"reason" binding:"required,max=512"`
}

// ListAuditsResponse contains one page of ReleaseAudit records.
type ListAuditsResponse struct {
	// Items contains the records on this page.
	Items []ReleaseAudit `json:"items"`

	// NextCursor continues the list when there are more records.
	NextCursor string `json:"nextCursor,omitempty"`
}
