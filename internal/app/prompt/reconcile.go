package prompt

import (
	"context"
	"errors"
	"time"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/server-go/cron"
	"github.com/FlyTOmeLight/server-go/logger"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func terminalFields(status promptv1.ReleaseStatus, revision *int64, meta auditReplay) map[string]any {
	return map[string]any{
		"status": status, "lease_until": nil, "resolved_at": gorm.Expr("CURRENT_TIMESTAMP"),
		"to_alias_revision": revision, "request_fingerprint": meta.encode(),
	}
}

func (s *Service) backfillArchivedAt(ctx context.Context, assetID any, updatedAt time.Time) {
	archived := updatedAt
	if archived.IsZero() {
		archived = time.Now().UTC()
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_ = s.db.WithContext(writeCtx).Model(&table.PromptAsset{}).
		Where("id = ? AND archived_at IS NULL", assetID).
		Update("archived_at", archived).Error
}

func (s *Service) putRelease(
	r *request,
	row *table.PromptReleaseAudit,
	meta auditReplay,
) (*promptv1.ReleaseAudit, error) {
	// The Artifact API uses revision CAS and has no requestKey field on PutAlias.
	// The persisted request key above prevents all duplicate downstream writes.
	timeout, cancel := context.WithDeadline(r.ctx, *row.LeaseUntil)
	defer cancel()
	// Re-check remote archive state after the pending audit is committed (so no
	// new archive can start concurrently). This closes the window where a prior
	// archive committed remotely before its local archived_at update failed.
	remote, checkErr := s.artifact.GetArtifact(
		timeout,
		r.identity,
		&artifactv1.GetArtifactRequest{ArtifactPath: r.path()},
	)
	if checkErr != nil || remote.ID != r.asset.ArtifactID || remote.State != artifactv1.ArtifactActive {
		api := failure(503, promptv1.CodeArtifactStoreUnavailable, "Artifact Store returned an invalid asset")
		if checkErr != nil {
			api = artifactError(checkErr)
		} else if remote.ID == r.asset.ArtifactID && remote.State == artifactv1.ArtifactArchived {
			s.backfillArchivedAt(r.ctx, r.asset.ID, remote.UpdatedAt)
			api = failure(409, promptv1.CodeArtifactArchived, "Asset is archived")
		}
		meta.Failure = newAuditFailure(api)
		writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
		defer cancelWrite()
		if err := s.db.WithContext(writeCtx).Model(row).Where("status = ?", promptv1.ReleaseStatusPending).
			Updates(terminalFields(promptv1.ReleaseStatusFailed, nil, meta)).Error; err != nil {
			return nil, failure(
				503,
				promptv1.CodeReleaseOutcomeUnknown,
				"Release outcome could not be recorded; reconciliation is pending",
			)
		}
		return nil, api
	}
	out, err := s.artifact.PutAlias(timeout, r.identity, &artifactv1.PutAliasRequest{
		AliasPath: artifactv1.AliasPath{ArtifactPath: r.path(), Name: string(row.Alias)},
		VersionID: meta.TargetID, ExpectedRevision: &row.FromAliasRevision,
	})
	status := promptv1.ReleaseStatusSucceeded
	var revision *int64
	var upstream *artifactv1.ErrorResponse
	if err == nil && applied(row, meta, out) && out.ArtifactID == r.asset.ArtifactID &&
		out.Target.ArtifactID == r.asset.ArtifactID && out.Name == string(row.Alias) {
		revision = &out.Revision
	} else if err != nil && !client.IsOperationOutcomeUnknown(err) && errors.As(err, &upstream) &&
		upstream.Status >= 400 && upstream.Status < 500 && upstream.Status != 408 && upstream.Status != 429 {
		status = promptv1.ReleaseStatusFailed
		meta.Failure = newAuditFailure(artifactError(err))
	} else {
		return nil, failure(
			503,
			promptv1.CodeReleaseOutcomeUnknown,
			"Release outcome could not be confirmed; reconciliation is pending",
		)
	}
	// Record a known remote result even if the HTTP caller has disconnected.
	ctx, cancelWrite := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancelWrite()
	db := s.db.WithContext(ctx)
	if err := db.Model(row).
		Where("status = ?", promptv1.ReleaseStatusPending).
		Updates(terminalFields(status, revision, meta)).
		Error; err != nil {
		return nil, failure(
			503,
			promptv1.CodeReleaseOutcomeUnknown,
			"Release outcome could not be recorded; reconciliation is pending",
		)
	}
	if err := db.Take(row, "id = ?", row.ID).Error; err != nil {
		return nil, failure(503, promptv1.CodeReleaseOutcomeUnknown, "Release outcome could not be read")
	}
	return auditStatus(row)
}

func applied(row *table.PromptReleaseAudit, meta auditReplay, alias *artifactv1.AliasResponse) bool {
	return alias != nil && alias.Target != nil && alias.Revision > row.FromAliasRevision &&
		alias.Revision-1 == row.FromAliasRevision && alias.Target.ID == meta.TargetID &&
		alias.Target.Sequence == row.ToVersion
}

// ReconcileExpired checks expired pending releases against Artifact Store.
func (s *Service) ReconcileExpired(ctx context.Context) error {
	const eligible = "status = ? AND lease_until < NOW()"
	var rows []table.PromptReleaseAudit
	if err := s.db.WithContext(ctx).
		Where(eligible, promptv1.ReleaseStatusPending).
		Order("lease_until ASC, id ASC").
		Limit(100).
		Find(&rows).
		Error; err != nil {
		return err
	}
	var failures []error
	for i := range rows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		row := &rows[i]
		meta := replayMeta(row)
		fields, err := s.reconcile(ctx, row, meta)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		change := s.db.WithContext(ctx).Model(row).Where(eligible, promptv1.ReleaseStatusPending).
			Where("request_fingerprint = ?", row.RequestFingerprint).Updates(fields)
		if change.Error != nil {
			failures = append(failures, change.Error)
		}
		if change.RowsAffected == 1 && fields["status"] == promptv1.ReleaseStatusUnknown {
			logger.Warnf(ctx, "Release audit %s for alias %s requires manual resolution", row.ID, row.Alias)
		}
	}
	return errors.Join(failures...)
}

func (s *Service) reconcile(
	ctx context.Context,
	row *table.PromptReleaseAudit,
	meta auditReplay,
) (map[string]any, error) {
	asset, err := table.GetPromptAsset(ctx, s.db, row.TenantID, projectPointer(row.ProjectID), row.AssetID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return map[string]any{"status": promptv1.ReleaseStatusUnknown, "lease_until": nil}, nil
	}
	if err != nil {
		return nil, err
	}
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r := &request{ctx: call, asset: asset, identity: client.ArtifactIdentity{
		TenantID: row.TenantID, ProjectID: row.ProjectID, ActorID: row.ActorID,
	}}
	current, err := s.aliasState(r, row.Alias)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		meta.Checks++
		if meta.Checks < 3 {
			return map[string]any{"request_fingerprint": meta.encode()}, nil
		}
		return map[string]any{
			"status":              promptv1.ReleaseStatusUnknown,
			"lease_until":         nil,
			"request_fingerprint": meta.encode(),
		}, nil
	}
	if current.Revision == row.FromAliasRevision && sameTarget(row.FromVersion, current.Target) {
		meta.Failure = newAuditFailure(
			failure(409, promptv1.CodeRevisionConflict, "The alias update did not take effect"),
		)
		return terminalFields(promptv1.ReleaseStatusFailed, nil, meta), nil
	}
	if meta.TargetID == "" && current.Target != nil && current.Target.Sequence == row.ToVersion {
		// Older audit records store the target number without the remote ID.
		v, err := s.versionByNumber(r, row.ToVersion)
		if err == nil {
			meta.TargetID = v.ID
		}
	}
	if applied(row, meta, current) {
		return terminalFields(promptv1.ReleaseStatusSucceeded, &current.Revision, meta), nil
	}
	return map[string]any{
		"status":              promptv1.ReleaseStatusUnknown,
		"lease_until":         nil,
		"request_fingerprint": meta.encode(),
	}, nil
}

func sameTarget(previous *int64, target *artifactv1.VersionIdentity) bool {
	if previous == nil || target == nil {
		return previous == nil && target == nil
	}
	return *previous == target.Sequence
}

// NewReconcileManager schedules one pending lease scan per cron tick.
func (s *Service) NewReconcileManager(interval time.Duration) (*cron.TaskManager, error) {
	if interval < 0 {
		return nil, errors.New("ReconcileInterval must be non-negative")
	}
	if interval == 0 {
		interval = 5 * time.Second
	}
	if partial := interval % time.Second; partial != 0 {
		// Round up without overflowing time.Duration.
		interval -= partial
		const maxInterval = time.Duration(1<<63 - 1)
		if interval <= maxInterval-time.Second {
			interval += time.Second
		}
	}
	manager, err := cron.NewTaskManager(interval, 1, true)
	if err != nil {
		return nil, err
	}
	manager.SetErrorHandler(func(err error) {
		if !errors.Is(err, context.Canceled) {
			logger.Errorf(context.Background(), "Release reconciliation failed: %v", err)
		}
	})
	task := &reconcileTask{service: s}
	err = manager.RegisterSyncHandler(func(context.Context) (map[string]*cron.PeriodTask, error) {
		// A PeriodTask starts once per instance. Each tick publishes a new
		// instance for one scan, and the manager drains the previous instance.
		return map[string]*cron.PeriodTask{task.Name(): cron.NewPeriodTask(task, nil, cron.Recreate, true)}, nil
	})
	if err != nil {
		return nil, errors.Join(err, manager.Stop(context.Background()))
	}
	return manager, nil
}

type reconcileTask struct {
	service *Service
}

var _ cron.Task = (*reconcileTask)(nil)

func (t *reconcileTask) Name() string { return "prompt-release-reconciliation" }

func (t *reconcileTask) Init(context.Context) error { return nil }

func (t *reconcileTask) Start(ctx context.Context) error { return t.service.ReconcileExpired(ctx) }

func (t *reconcileTask) Stop(context.Context) error { return nil }
