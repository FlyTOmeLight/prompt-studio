package table

import (
	"context"
	"encoding/json"
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

// PromptAssetTenantNameIndex enforces unique names by tenant and kind for tenant-shared assets.
const PromptAssetTenantNameIndex = "CREATE UNIQUE INDEX IF NOT EXISTS uk_prompt_assets_tenant_name ON prompt_assets (tenant_id, kind, LOWER(name)) WHERE project_id IS NULL"

// PromptAssetProjectNameIndex enforces unique names by project and kind.
const PromptAssetProjectNameIndex = "CREATE UNIQUE INDEX IF NOT EXISTS uk_prompt_assets_project_name ON prompt_assets (tenant_id, project_id, kind, LOWER(name)) WHERE project_id IS NOT NULL"

// PromptAsset stores project or tenant-shared metadata for an upstream prompt or snippet.
type PromptAsset struct {
	ID               uuid.UUID              `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`              // ID identifies the record.
	TenantID         string                 `gorm:"type:text;not null"`                                          // TenantID is the Forge tenant ID.
	ProjectID        *string                `gorm:"type:text"`                                                   // ProjectID selects the project; nil identifies a tenant-shared asset.
	Kind             promptv1.AssetKind     `gorm:"type:text;not null"`                                          // Kind identifies a prompt or snippet.
	PromptType       *promptspec.PromptType `gorm:"type:text"`                                                   // PromptType is text or chat for prompt assets.
	Name             string                 `gorm:"type:text;not null"`                                          // Name is the human-readable asset name.
	Description      string                 `gorm:"type:text;not null;default:''"`                               // Description describes how the asset is used.
	ArtifactID       string                 `gorm:"type:text;not null;uniqueIndex:uk_prompt_assets_artifact_id"` // ArtifactID is the associated Artifact Store ID.
	LatestVersion    int64                  `gorm:"not null;default:0"`                                          // LatestVersion is the latest local version number, or zero before publication.
	ProdRequireAdmin bool                   `gorm:"not null;default:false"`                                      // ProdRequireAdmin requires manage access in the asset scope for production releases.
	ProdRequireEval  bool                   `gorm:"not null;default:false"`                                      // ProdRequireEval records whether production releases require a successful evaluation.
	LabelsJSON       map[string]string      `gorm:"type:jsonb;serializer:json;not null;default:'{}'"`            // LabelsJSON stores caller-defined labels as JSONB.
	ArchivedAt       *time.Time             `gorm:"type:timestamptz"`                                            // ArchivedAt records when the upstream asset was archived.
	CreatedAt        time.Time              `gorm:"type:timestamptz;not null"`                                   // CreatedAt records creation time.
	UpdatedAt        time.Time              `gorm:"type:timestamptz;not null"`                                   // UpdatedAt records the last update time.
}

// TableName returns the PostgreSQL table name.
func (PromptAsset) TableName() string { return "prompt_assets" }

// GetPromptAsset loads the asset in the exact scope. A nil project selects tenant-shared assets.
func GetPromptAsset(
	ctx context.Context,
	db *gorm.DB,
	tenant string,
	project *string,
	id uuid.UUID,
) (*PromptAsset, error) {
	var row PromptAsset
	err := ScopePromptAssets(db.WithContext(ctx), tenant, project).Where("id = ?", id).Take(&row).Error
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ScopePromptAssets restricts an asset query to one tenant or project.
func ScopePromptAssets(db *gorm.DB, tenantID string, projectID *string) *gorm.DB {
	query := db.Where("tenant_id = ?", tenantID)
	if projectID == nil {
		return query.Where("project_id IS NULL")
	}
	return query.Where("project_id = ?", *projectID)
}

// PromptDependency records the exact snippet version used by a published prompt.
type PromptDependency struct {
	TenantID          string    `gorm:"type:text;not null;uniqueIndex:uk_prompt_dependencies_alias,priority:1;index:idx_prompt_dependencies_snippet,priority:1"` // TenantID is the Forge tenant ID.
	PromptAssetID     uuid.UUID `gorm:"type:uuid;not null;uniqueIndex:uk_prompt_dependencies_alias,priority:2"`                                                  // PromptAssetID is the Prompt Studio ID of the referencing prompt.
	PromptVersion     int64     `gorm:"not null;uniqueIndex:uk_prompt_dependencies_alias,priority:3"`                                                            // PromptVersion is the published sequence number of the referencing prompt.
	SnippetAssetID    uuid.UUID `gorm:"type:uuid;not null;index:idx_prompt_dependencies_snippet,priority:2"`                                                     // SnippetAssetID identifies the referenced snippet within Prompt Studio.
	SnippetAlias      string    `gorm:"type:text;not null;uniqueIndex:uk_prompt_dependencies_alias,priority:4"`                                                  // SnippetAlias is the name used for the snippet within the prompt.
	SnippetVersionURI string    `gorm:"type:text;not null"`                                                                                                      // SnippetVersionURI identifies the immutable snippet version used at publication.
	CreatedAt         time.Time `gorm:"type:timestamptz;not null"`                                                                                               // CreatedAt records creation time.
}

// TableName returns the PostgreSQL table name.
func (PromptDependency) TableName() string { return "prompt_dependencies" }

// DependenciesBySnippet finds tenant references; callers must filter joined assets by project access.
func DependenciesBySnippet(db *gorm.DB, tenantID string, snippetAssetID uuid.UUID) *gorm.DB {
	where := "prompt_dependencies.tenant_id = ? AND prompt_dependencies.snippet_asset_id = ?"
	return db.Model(&PromptDependency{}).Where(where, tenantID, snippetAssetID)
}

const PromptEvalRequestIndex = "CREATE UNIQUE INDEX IF NOT EXISTS uk_prompt_eval_request ON prompt_eval_runs (tenant_id, project_id, request_key) WHERE request_key IS NOT NULL"

// PromptEvalRun stores evaluation outcomes for a published prompt version.
type PromptEvalRun struct {
	LeaseUntil         *time.Time      `gorm:"type:timestamptz;index:idx_prompt_eval_running,where:status = 'running'"`
	RequestKey         *string         `gorm:"type:varchar(64)"`
	RequestFingerprint string          `gorm:"type:text;not null;default:''"`
	ID                 uuid.UUID       `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`                   // ID identifies the record.
	TenantID           string          `gorm:"type:text;not null;index:idx_prompt_eval_runs_version,priority:1"` // TenantID is the Forge tenant ID.
	ProjectID          string          `gorm:"type:text;not null;index:idx_prompt_eval_runs_version,priority:2"` // ProjectID is the Forge project ID.
	AssetID            uuid.UUID       `gorm:"type:uuid;not null;index:idx_prompt_eval_runs_version,priority:3"` // AssetID is the Prompt Studio asset ID.
	VersionNumber      int64           `gorm:"not null;index:idx_prompt_eval_runs_version,priority:4"`           // VersionNumber is the published version sequence number.
	VersionURI         string          `gorm:"type:text;not null"`                                               // VersionURI locates the immutable version in Artifact Store.
	BaselineVersionURI *string         `gorm:"type:text"`                                                        // BaselineVersionURI selects the optional comparison version.
	DatasetURI         *string         `gorm:"type:text"`                                                        // DatasetURI locates the dataset used for the evaluation.
	Source             string          `gorm:"type:text;not null"`                                               // Source records what initiated the evaluation.
	Status             string          `gorm:"type:text;not null"`                                               // Status records the current state.
	SummaryJSON        json.RawMessage `gorm:"type:jsonb;serializer:json"`                                       // SummaryJSON stores the evaluation summary as JSONB.
	ReportURI          *string         `gorm:"type:text"`                                                        // ReportURI locates the evaluation report when present.
	CreatedBy          string          `gorm:"type:text;not null"`                                               // CreatedBy identifies the actor who created the record.
	CreatedAt          time.Time       `gorm:"type:timestamptz;not null"`                                        // CreatedAt records creation time.
	FinishedAt         *time.Time      `gorm:"type:timestamptz"`                                                 // FinishedAt records when the evaluation reached a terminal state.
}

// TableName returns the PostgreSQL table name.
func (PromptEvalRun) TableName() string { return "prompt_eval_runs" }

// PromptReleaseAuditInflightIndex admits one pending or unknown transition per asset and alias.
const PromptReleaseAuditInflightIndex = "CREATE UNIQUE INDEX IF NOT EXISTS uk_prompt_release_audits_inflight " +
	"ON prompt_release_audits (asset_id, alias) WHERE status IN ('" +
	string(promptv1.ReleaseStatusPending) + "', '" + string(promptv1.ReleaseStatusUnknown) + "')"

// PromptReleaseAudit records the lease and outcome of an alias transition.
type PromptReleaseAudit struct {
	ID                 uuid.UUID              `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`                                                                              // ID identifies the record.
	TenantID           string                 `gorm:"type:text;not null;uniqueIndex:uk_prompt_release_audits_request,priority:1;index:idx_prompt_release_audits_asset,priority:1"` // TenantID is the Forge tenant ID.
	ProjectID          string                 `gorm:"type:text;not null;uniqueIndex:uk_prompt_release_audits_request,priority:2;index:idx_prompt_release_audits_asset,priority:2"` // ProjectID is the Forge project ID or empty for a tenant-scoped asset.
	AssetID            uuid.UUID              `gorm:"type:uuid;not null;index:idx_prompt_release_audits_asset,priority:3"`                                                         // AssetID is the Prompt Studio asset ID.
	Alias              promptv1.ReleaseAlias  `gorm:"type:text;not null"`                                                                                                          // Alias identifies the staging, preview or production environment.
	Action             promptv1.ReleaseAction `gorm:"type:text;not null"`                                                                                                          // Action is promote or rollback.
	Status             promptv1.ReleaseStatus `gorm:"type:text;not null"`                                                                                                          // Status is pending, succeeded, failed or unknown.
	LeaseUntil         *time.Time             `gorm:"type:timestamptz"`                                                                                                            // LeaseUntil is when reconciliation may inspect a pending release.
	FromVersion        *int64                 // FromVersion is the previous target version, if one existed.
	FromAliasRevision  int64                  `gorm:"not null;default:0"` // FromAliasRevision is the alias revision read before the transition.
	ToVersion          int64                  `gorm:"not null"`           // ToVersion is the target version requested by the transition.
	ToAliasRevision    *int64                 // ToAliasRevision is the confirmed revision of the changed alias when known.
	TargetAgentID      *string                `gorm:"type:text"` // TargetAgentID stores the optional target agent for a scoped release.
	CanaryWeight       *int                   // CanaryWeight stores the optional canary traffic weight.
	Force              bool                   `gorm:"not null;default:false"`                                                            // Force records a request to bypass the production compatibility check.
	Reason             string                 `gorm:"type:text;not null;default:''"`                                                     // Reason records the justification supplied for the change.
	EvalRunID          *uuid.UUID             `gorm:"type:uuid"`                                                                         // EvalRunID identifies the evaluation supporting the release when present.
	ActorID            string                 `gorm:"type:text;not null"`                                                                // ActorID identifies the verified actor who requested the transition.
	RequestKey         string                 `gorm:"type:varchar(64);not null;uniqueIndex:uk_prompt_release_audits_request,priority:3"` // RequestKey is the scoped idempotency key for this transition.
	RequestFingerprint string                 `gorm:"type:text;not null"`                                                                // RequestFingerprint stores the request digest and replay metadata.
	CreatedAt          time.Time              `gorm:"type:timestamptz;not null"`                                                         // CreatedAt records creation time.
	ResolvedAt         *time.Time             `gorm:"type:timestamptz"`                                                                  // ResolvedAt records when the audit reached a terminal state.
}

// TableName returns the PostgreSQL table name.
func (PromptReleaseAudit) TableName() string { return "prompt_release_audits" }
