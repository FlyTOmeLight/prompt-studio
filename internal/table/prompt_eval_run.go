package table

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type PromptEvalRun struct {
	ID                 uuid.UUID       `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	TenantID           string          `gorm:"type:text;not null;index:idx_prompt_eval_runs_version,priority:1"`
	ProjectID          string          `gorm:"type:text;not null;index:idx_prompt_eval_runs_version,priority:2"`
	AssetID            uuid.UUID       `gorm:"type:uuid;not null;index:idx_prompt_eval_runs_version,priority:3"`
	VersionNumber      int64           `gorm:"not null;index:idx_prompt_eval_runs_version,priority:4"`
	VersionURI         string          `gorm:"type:text;not null"`
	BaselineVersionURI *string         `gorm:"type:text"`
	DatasetURI         *string         `gorm:"type:text"`
	Source             string          `gorm:"type:text;not null"`
	Status             string          `gorm:"type:text;not null"`
	SummaryJSON        json.RawMessage `gorm:"type:jsonb;serializer:json"`
	ReportURI          *string         `gorm:"type:text"`
	CreatedBy          string          `gorm:"type:text;not null"`
	CreatedAt          time.Time       `gorm:"type:timestamptz;not null"`
	FinishedAt         *time.Time      `gorm:"type:timestamptz"`
}

func (PromptEvalRun) TableName() string { return "prompt_eval_runs" }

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
