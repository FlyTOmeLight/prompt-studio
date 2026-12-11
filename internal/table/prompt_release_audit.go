package table

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

// PromptReleaseAuditInflightIndex admits one pending or unknown transition per asset and alias.
const PromptReleaseAuditInflightIndex = "CREATE UNIQUE INDEX IF NOT EXISTS uk_prompt_release_audits_inflight " +
	"ON prompt_release_audits (asset_id, alias) WHERE status IN ('" +
	string(promptv1.ReleaseStatusPending) + "', '" + string(promptv1.ReleaseStatusUnknown) + "')"

// PromptReleaseAudit records the lease and outcome of an alias transition.
type PromptReleaseAudit struct {
	// ID is the unique identifier of this record.
	ID uuid.UUID `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`

	// TenantID is the Forge tenant ID.
	TenantID string `gorm:"type:text;not null;uniqueIndex:uk_prompt_release_audits_request,priority:1;index:idx_prompt_release_audits_asset,priority:1"`

	// ProjectID is the Forge project ID or empty for a tenant-scoped asset.
	ProjectID string `gorm:"type:text;not null;uniqueIndex:uk_prompt_release_audits_request,priority:2;index:idx_prompt_release_audits_asset,priority:2"`

	// AssetID is the Prompt Studio asset ID.
	AssetID uuid.UUID `gorm:"type:uuid;not null;index:idx_prompt_release_audits_asset,priority:3"`

	// Alias identifies the staging, preview or production environment.
	Alias promptv1.ReleaseAlias `gorm:"type:text;not null"`

	// Action is promote or rollback.
	Action promptv1.ReleaseAction `gorm:"type:text;not null"`

	// Status is pending, succeeded, failed or unknown.
	Status promptv1.ReleaseStatus `gorm:"type:text;not null"`

	// LeaseUntil is the deadline for a pending transition before reconciliation can inspect it.
	LeaseUntil *time.Time `gorm:"type:timestamptz"`

	// FromVersion is the previous target version, if one existed.
	FromVersion *int64

	// FromAliasRevision is the alias revision read before the transition.
	FromAliasRevision int64 `gorm:"not null;default:0"`

	// ToVersion is the target version requested by the transition.
	ToVersion int64 `gorm:"not null"`

	// ToAliasRevision is the confirmed revision of the changed alias when known.
	ToAliasRevision *int64

	// TargetAgentID stores the optional target agent for a scoped release.
	TargetAgentID *string `gorm:"type:text"`

	// CanaryWeight stores the optional canary traffic weight.
	CanaryWeight *int

	// Force records a request to bypass the production compatibility check.
	Force bool `gorm:"not null;default:false"`

	// Reason records the justification supplied for the change.
	Reason string `gorm:"type:text;not null;default:''"`

	// EvalRunID identifies the evaluation supporting the release when present.
	EvalRunID *uuid.UUID `gorm:"type:uuid"`

	// ActorID identifies the verified actor who requested the transition.
	ActorID string `gorm:"type:text;not null"`

	// RequestKey is the scoped idempotency key for this transition.
	RequestKey string `gorm:"type:varchar(64);not null;uniqueIndex:uk_prompt_release_audits_request,priority:3"`

	// RequestFingerprint stores the request digest and replay metadata.
	RequestFingerprint string `gorm:"type:text;not null"`

	// CreatedAt records when the record was created.
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`

	// ResolvedAt records when the audit reached a terminal state.
	ResolvedAt *time.Time `gorm:"type:timestamptz"`
}

// TableName returns the PostgreSQL table name.
func (PromptReleaseAudit) TableName() string { return "prompt_release_audits" }

// GetPromptReleaseAuditByRequestKey looks up an alias transition by its scoped idempotency key.
func GetPromptReleaseAuditByRequestKey(
	ctx context.Context,
	db *gorm.DB,
	tenantID, projectID, requestKey string,
) (*PromptReleaseAudit, error) {
	var audit PromptReleaseAudit
	if err := db.WithContext(ctx).
		Where("tenant_id = ? AND project_id = ? AND request_key = ?", tenantID, projectID, requestKey).
		Take(&audit).Error; err != nil {
		return nil, err
	}
	return &audit, nil
}
