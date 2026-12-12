package prompt

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	pv1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

const (
	evalLeaseDuration = 2 * time.Minute
	evalLeaseExpired  = "evaluation lease expired before completion"
)

// A reservation is never reassigned. A late writer must observe the stored
// outcome instead of turning an expired or reconciled run into gate evidence.
func liveEval(db *gorm.DB, id uuid.UUID) *gorm.DB {
	return db.Model(&table.PromptEvalRun{}).
		Where("id = ? AND status = ? AND lease_until >= clock_timestamp()", id, pv1.EvalStatusRunning)
}

func expireEvals(db *gorm.DB) error {
	// Rows written before leases were added have no deadline.
	return db.Model(&table.PromptEvalRun{}).
		Where("status = ?", pv1.EvalStatusRunning).
		Where("lease_until < clock_timestamp() OR (lease_until IS NULL AND created_at < clock_timestamp() - ? * interval '1 second')", evalLeaseDuration.Seconds()).
		Updates(map[string]any{
			"status":       pv1.EvalStatusError,
			"lease_until":  nil,
			"finished_at":  gorm.Expr("clock_timestamp()"),
			"summary_json": gorm.Expr("jsonb_build_object('error', ?::text)", evalLeaseExpired),
		}).Error
}

func storedEval(db *gorm.DB, id uuid.UUID) (*pv1.EvalRunResponse, error) {
	if err := expireEvals(db.Where("id = ?", id)); err != nil {
		return nil, err
	}
	var stored table.PromptEvalRun
	if err := db.Take(&stored, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return evalOutcome(&stored)
}

func renewEval(db *gorm.DB, id uuid.UUID) *gorm.DB {
	return liveEval(
		db,
		id,
	).Update("lease_until", gorm.Expr("clock_timestamp() + ? * interval '1 second'", evalLeaseDuration.Seconds()))
}

// The caller waits for the heartbeat on exit, including on cancellation.
// Losing the lease stops queued inference and cancels in-flight calls.
func (s *Service) maintainEvalLease(parent context.Context, id uuid.UUID) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		ticker := time.NewTicker(evalLeaseDuration / 3)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				call, stop := context.WithTimeout(ctx, 5*time.Second)
				result := renewEval(s.db.WithContext(call), id)
				stop()
				if result.Error != nil || result.RowsAffected == 0 {
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(); <-done }
}

func finishEval(db *gorm.DB, row *table.PromptEvalRun) (*pv1.EvalRunResponse, error) {
	var finished table.PromptEvalRun
	res := liveEval(db, row.ID).Model(&finished).Clauses(clause.Returning{}).Updates(map[string]any{
		"status":       row.Status,
		"summary_json": row.SummaryJSON,
		"finished_at":  gorm.Expr("clock_timestamp()"),
		"lease_until":  nil,
	})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return storedEval(db, row.ID)
	}
	return evalOutcome(&finished)
}
