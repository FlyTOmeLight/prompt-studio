package schema

import (
	"context"
	"fmt"

	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/table"
)

// Init creates the Prompt Studio tables and indexes in one transaction.
func Init(ctx context.Context, db *gorm.DB) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(
			"SELECT pg_advisory_xact_lock(hashtext('prompt-studio/schema'), hashtext(coalesce(current_schema(), '')))",
		).Error; err != nil {
			return fmt.Errorf("lock prompt studio schema: %w", err)
		}
		if err := tx.AutoMigrate(
			&table.PromptAsset{},
			&table.PromptDependency{},
			&table.PromptEvalRun{},
			&table.PromptReleaseAudit{},
		); err != nil {
			return fmt.Errorf("migrate prompt studio tables: %w", err)
		}
		for _, index := range []string{
			table.PromptAssetTenantNameIndex,
			table.PromptAssetProjectNameIndex,
			table.PromptEvalRequestIndex,
			table.PromptReleaseAuditInflightIndex,
		} {
			if err := tx.Exec(index).Error; err != nil {
				return fmt.Errorf("create prompt studio index: %w", err)
			}
		}
		return nil
	})
}
