package promptv1

import (
	"time"

	"github.com/FlyTOmeLight/server-go/apierr"
	"github.com/google/uuid"
)

// AliasPath selects an environment alias of a prompt asset.
type AliasPath struct {
	AssetPath
	Alias ReleaseAlias `json:"-" uri:"alias" form:"-" binding:"required"` // Alias is staging, preview or production.
}

// Alias describes the current target for an environment.
type Alias struct {
	Alias         ReleaseAlias `json:"alias" swaggertype:"string" enums:"staging,preview,production"` // Alias identifies the staging, preview or production environment.
	Revision      int64        `json:"revision"`                                                      // Revision is the alias revision; zero indicates it has never been set.
	VersionNumber *int64       `json:"versionNumber"`                                                 // VersionNumber is the active published sequence number, if set.
	VersionID     *string      `json:"versionID"`                                                     // VersionID is the current immutable version ID, if set.
	VersionURI    *string      `json:"versionURI"`                                                    // VersionURI locates the current immutable version, if set.
	UpdatedAt     *time.Time   `json:"updatedAt"`                                                     // UpdatedAt records when Prompt Studio last confirmed a release to this alias.
}

// ListAliasesResponse contains the environment aliases of a prompt.
type ListAliasesResponse struct {
	Items []Alias `json:"items"`
}

// CompatibilityRequest selects a published version to compare with the current alias.
type CompatibilityRequest struct {
	TargetVersion int64 `json:"targetVersion" binding:"required,min=1"`
}

// CompatibilityIssue describes one contract change.
type CompatibilityIssue struct {
	Code    string `json:"code"`    // Code is the machine-readable compatibility diagnostic.
	Field   string `json:"field"`   // Field is the dotted path to the changed field.
	Message string `json:"message"` // Message describes the diagnostic in human-readable terms.
}

// CompatibilityResponse describes the impact of a proposed alias transition.
type CompatibilityResponse struct {
	CurrentVersion  *int64               `json:"currentVersion"`  // CurrentVersion is the alias target at check time, if one exists.
	TargetVersion   int64                `json:"targetVersion"`   // TargetVersion is the candidate published version.
	Compatible      bool                 `json:"compatible"`      // Compatible reports whether the target preserves the current contract.
	BreakingChanges []CompatibilityIssue `json:"breakingChanges"` // BreakingChanges lists changes that break the current contract.
	Warnings        []CompatibilityIssue `json:"warnings"`        // Warnings lists other changes callers may want to review.
}

// CompatibilityDetails contains the diagnostics for a blocked release.
type CompatibilityDetails struct {
	BreakingChanges []CompatibilityIssue `json:"breakingChanges"` // BreakingChanges contains schema changes that break the current contract.
	Warnings        []CompatibilityIssue `json:"warnings"`        // Warnings contains other schema changes callers may want to review.
}

// CompatibilityErrorResponse reports a production incompatibility.
type CompatibilityErrorResponse struct {
	apierr.Error
	Details CompatibilityDetails `json:"details"` // Details contains the compatibility diagnostics.
}

// ValidationErrorResponse reports invalid input and may identify a field.
type ValidationErrorResponse struct {
	apierr.Error
	Details *ValidationDetails `json:"details,omitempty"` // Details identifies the invalid field when supplied.
}

// ValidationDetails identifies the invalid field by dotted JSON path.
type ValidationDetails struct {
	Field string `json:"field"`
}

// ReleaseRequest promotes a prompt alias.
type ReleaseRequest struct {
	EvalRunID     *string `json:"evalRunId,omitempty"`                    // Select a passed run instead of the latest passing evaluation.
	TargetVersion int64   `json:"targetVersion" binding:"required,min=1"` // TargetVersion is the candidate published version.
	Force         bool    `json:"force"`                                  // Force bypasses the production compatibility check. When true, Reason is required.
	Reason        string  `json:"reason" binding:"max=512"`               // Reason records the justification supplied for the change.
}

// RollbackRequest rolls a prompt alias back to a published version.
type RollbackRequest struct {
	TargetVersion int64  `json:"targetVersion" binding:"required,min=1"` // TargetVersion is the published version to restore.
	Force         bool   `json:"force"`                                  // Force bypasses the production compatibility check.
	Reason        string `json:"reason" binding:"required,max=512"`      // Reason is the nonblank justification for the rollback.
}

// ReleaseAudit is the durable record of one alias transition or Agent rollout.
type ReleaseAudit struct {
	TargetAgentID              *string       `json:"targetAgentID,omitempty"`
	CanaryWeight               *int          `json:"canaryWeight,omitempty"`
	ForceMigrateActiveSessions bool          `json:"forceMigrateActiveSessions,omitempty"`
	SubAgentName               string        `json:"subAgentName,omitempty"`
	EvalRunID                  *string       `json:"evalRunId,omitempty"`                                                                                               // Evaluation used for production promotion.
	ID                         uuid.UUID     `json:"id"`                                                                                                                // ID is the unique identifier of this record.
	TenantID                   string        `json:"tenantID"`                                                                                                          // TenantID is the Forge tenant ID.
	ProjectID                  string        `json:"projectID,omitempty"`                                                                                               // ProjectID is the Forge project ID, omitted for tenant-scoped assets.
	AssetID                    uuid.UUID     `json:"assetID"`                                                                                                           // AssetID is the Prompt Studio asset ID.
	Alias                      ReleaseAlias  `json:"alias" swaggertype:"string"`                                                                                        // Alias identifies an environment or agent:<id>.
	Action                     ReleaseAction `json:"action" enums:"promote,rollback,agent_canary_start,agent_canary_adjust,agent_canary_promote,agent_canary_rollback"` // Action identifies the release operation.
	Status                     ReleaseStatus `json:"status" swaggertype:"string" enums:"pending,succeeded,failed,unknown"`                                              // Status is pending, succeeded, failed or unknown.
	LeaseUntil                 *time.Time    `json:"leaseUntil"`                                                                                                        // LeaseUntil is the deadline for a pending transition before reconciliation.
	FromVersion                *int64        `json:"fromVersion"`                                                                                                       // FromVersion is the previous target version, if one existed.
	FromAliasRevision          int64         `json:"fromAliasRevision"`                                                                                                 // Expected alias or Agent rollout revision.
	ToVersion                  int64         `json:"toVersion"`                                                                                                         // ToVersion is the target version requested by the transition.
	ToAliasRevision            *int64        `json:"toAliasRevision"`                                                                                                   // Confirmed alias or Agent rollout revision, when known.
	Force                      bool          `json:"force"`                                                                                                             // Force records a request to bypass the production compatibility check.
	Reason                     string        `json:"reason"`                                                                                                            // Reason records the justification supplied for the change.
	ResolutionReason           string        `json:"resolutionReason,omitempty"`                                                                                        // ResolutionReason records the explanation for manual closure.
	ActorID                    string        `json:"actorID"`                                                                                                           // ActorID identifies the verified actor who requested the transition.
	RequestKey                 string        `json:"requestKey"`                                                                                                        // RequestKey is the scoped idempotency key for this transition.
	CreatedAt                  time.Time     `json:"createdAt"`                                                                                                         // CreatedAt records when the record was created.
	ResolvedAt                 *time.Time    `json:"resolvedAt"`                                                                                                        // ResolvedAt records when the audit reached a terminal state.
}

// ListAuditsRequest filters and pages release audits of an asset.
type ListAuditsRequest struct {
	AssetPath
	PageQuery
	Alias *ReleaseAlias `json:"-" form:"alias" uri:"-"` // Alias filters the list to one environment.
}

// AuditPath identifies a release audit of a prompt.
type AuditPath struct {
	AssetPath
	AuditID string `json:"-" uri:"auditID" form:"-" binding:"required"` // AuditID is the UUID of the release audit.
}

// ResolveAuditRequest manually closes a release with an unknown outcome.
type ResolveAuditRequest struct {
	ResolvedStatus  ReleaseStatus `json:"resolvedStatus" swaggertype:"string" binding:"required,oneof=succeeded failed" enums:"succeeded,failed"` // ResolvedStatus is the verified terminal status, succeeded or failed.
	ToAliasRevision *int64        `json:"toAliasRevision" binding:"omitempty,gte=0"`                                                              // ToAliasRevision is the observed alias revision, if known.
	Reason          string        `json:"reason" binding:"required,max=512"`                                                                      // Reason records how the operator determined the outcome.
}

// ListAuditsResponse contains one page of ReleaseAudit records.
type ListAuditsResponse struct {
	Items      []ReleaseAudit `json:"items"`                // Items contains the records on this page.
	NextCursor string         `json:"nextCursor,omitempty"` // NextCursor continues the list when there are more records.
}
