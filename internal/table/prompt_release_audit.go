package table

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const PromptReleaseAuditInflightIndex = "CREATE UNIQUE INDEX IF NOT EXISTS uk_prompt_release_audits_inflight ON prompt_release_audits (asset_id, alias) WHERE status IN ('pending', 'unknown')"

type PromptReleaseAudit struct {
	ID                 uuid.UUID  `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	TenantID           string     `gorm:"type:text;not null;uniqueIndex:uk_prompt_release_audits_request,priority:1;index:idx_prompt_release_audits_asset,priority:1"`
	ProjectID          string     `gorm:"type:text;not null;uniqueIndex:uk_prompt_release_audits_request,priority:2;index:idx_prompt_release_audits_asset,priority:2"`
	AssetID            uuid.UUID  `gorm:"type:uuid;not null;index:idx_prompt_release_audits_asset,priority:3"`
	Alias              string     `gorm:"type:text;not null"`
	Action             string     `gorm:"type:text;not null"`
	Status             string     `gorm:"type:text;not null"`
	LeaseUntil         *time.Time `gorm:"type:timestamptz"`
	FromVersion        *int64
	FromAliasRevision  int64 `gorm:"not null;default:0"`
	ToVersion          int64 `gorm:"not null"`
	ToAliasRevision    *int64
	TargetAgentID      *string `gorm:"type:text"`
	CanaryWeight       *int
	Force              bool       `gorm:"not null;default:false"`
	Reason             string     `gorm:"type:text;not null;default:''"`
	EvalRunID          *uuid.UUID `gorm:"type:uuid"`
	ActorID            string     `gorm:"type:text;not null"`
	RequestKey         string     `gorm:"type:varchar(64);not null;uniqueIndex:uk_prompt_release_audits_request,priority:3"`
	RequestFingerprint string     `gorm:"type:text;not null"`
	CreatedAt          time.Time  `gorm:"type:timestamptz;not null"`
	ResolvedAt         *time.Time `gorm:"type:timestamptz"`
}

func (PromptReleaseAudit) TableName() string { return "prompt_release_audits" }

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
