package table

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// PromptEvalRun stores evaluation outcomes for a published prompt version.
type PromptEvalRun struct {
	// ID is the unique identifier of this record.
	ID uuid.UUID `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`

	// TenantID is the Forge tenant ID.
	TenantID string `gorm:"type:text;not null;index:idx_prompt_eval_runs_version,priority:1"`

	// ProjectID is the Forge project ID.
	ProjectID string `gorm:"type:text;not null;index:idx_prompt_eval_runs_version,priority:2"`

	// AssetID is the Prompt Studio asset ID.
	AssetID uuid.UUID `gorm:"type:uuid;not null;index:idx_prompt_eval_runs_version,priority:3"`

	// VersionNumber is the published version sequence number.
	VersionNumber int64 `gorm:"not null;index:idx_prompt_eval_runs_version,priority:4"`

	// VersionURI locates the immutable version in Artifact Store.
	VersionURI string `gorm:"type:text;not null"`

	// BaselineVersionURI selects the optional comparison version.
	BaselineVersionURI *string `gorm:"type:text"`

	// DatasetURI locates the dataset used for the evaluation.
	DatasetURI *string `gorm:"type:text"`

	// Source records what initiated the evaluation.
	Source string `gorm:"type:text;not null"`

	// Status records the current state.
	Status string `gorm:"type:text;not null"`

	// SummaryJSON stores the evaluation summary as JSONB.
	SummaryJSON json.RawMessage `gorm:"type:jsonb;serializer:json"`

	// ReportURI locates the evaluation report when present.
	ReportURI *string `gorm:"type:text"`

	// CreatedBy identifies the actor who created the record.
	CreatedBy string `gorm:"type:text;not null"`

	// CreatedAt records when the record was created.
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`

	// FinishedAt records when the evaluation reached a terminal state.
	FinishedAt *time.Time `gorm:"type:timestamptz"`
}

// TableName returns the PostgreSQL table name.
func (PromptEvalRun) TableName() string { return "prompt_eval_runs" }

// GetPromptEvalRun loads one evaluation run in its exact project and asset scope.
func GetPromptEvalRun(
	ctx context.Context,
	db *gorm.DB,
	tenantID, projectID string,
	assetID, id uuid.UUID,
) (*PromptEvalRun, error) {
	var run PromptEvalRun
	if err := db.WithContext(ctx).
		Where("tenant_id = ? AND project_id = ? AND asset_id = ? AND id = ?", tenantID, projectID, assetID, id).
		Take(&run).Error; err != nil {
		return nil, err
	}
	return &run, nil
}
