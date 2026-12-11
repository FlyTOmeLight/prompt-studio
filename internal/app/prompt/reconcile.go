package prompt

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
)

func terminalFields(status string, revision *int64, meta auditReplay) map[string]any {
	return map[string]any{
		"status": status, "lease_until": nil, "resolved_at": gorm.Expr("CURRENT_TIMESTAMP"),
		"to_alias_revision": revision, "request_fingerprint": meta.encode(),
	}
}

func (s *Controller) backfillArchivedAt(ctx context.Context, assetID any, updatedAt time.Time) {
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

func (s *Controller) putRelease(r *request, row *table.PromptReleaseAudit, meta auditReplay) (any, error) {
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
		api := failure(503, "ArtifactStoreUnavailable", "Artifact Store returned an invalid asset")
		if checkErr != nil {
			api = artifactError(checkErr)
		} else if remote.ID == r.asset.ArtifactID && remote.State == artifactv1.ArtifactArchived {
			s.backfillArchivedAt(r.ctx, r.asset.ID, remote.UpdatedAt)
			api = failure(409, "ArtifactArchived", "Asset is archived")
		}
		meta.Failure = &auditFailure{Status: api.status, Code: api.code, Message: api.message}
		writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
		defer cancelWrite()
		if err := s.db.WithContext(writeCtx).Model(row).Where("status = 'pending'").
			Updates(terminalFields("failed", nil, meta)).Error; err != nil {
			return nil, failure(
				503,
				"ReleaseOutcomeUnknown",
				"Release outcome could not be recorded; reconciliation is pending",
			)
		}
		return nil, api
	}
	out, err := s.artifact.PutAlias(timeout, r.identity, &artifactv1.PutAliasRequest{
		AliasPath: artifactv1.AliasPath{ArtifactPath: r.path(), Name: row.Alias},
		VersionID: meta.TargetID, ExpectedRevision: &row.FromAliasRevision,
	})
	status := "succeeded"
	var revision *int64
	var upstream *artifactv1.ErrorResponse
	if err == nil && applied(row, meta, out) && out.ArtifactID == r.asset.ArtifactID &&
		out.Target.ArtifactID == r.asset.ArtifactID && out.Name == row.Alias {
		revision = &out.Revision
	} else if err != nil && !client.IsOperationOutcomeUnknown(err) && errors.As(err, &upstream) &&
		upstream.Status >= 400 && upstream.Status < 500 && upstream.Status != 408 && upstream.Status != 429 {
		status = "failed"
		api := artifactError(err)
		meta.Failure = &auditFailure{Status: api.status, Code: api.code, Message: api.message}
	} else {
		return nil, failure(
			503,
			"ReleaseOutcomeUnknown",
			"Release outcome could not be confirmed; reconciliation is pending",
		)
	}
	// Record a known remote result even if the HTTP caller has disconnected.
	ctx, cancelWrite := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancelWrite()
	db := s.db.WithContext(ctx)
	if err := db.Model(row).
		Where("status = 'pending'").
		Updates(terminalFields(status, revision, meta)).
		Error; err != nil {
		return nil, failure(
			503,
			"ReleaseOutcomeUnknown",
			"Release outcome could not be recorded; reconciliation is pending",
		)
	}
	if err := db.Take(row, "id = ?", row.ID).Error; err != nil {
		return nil, failure(503, "ReleaseOutcomeUnknown", "Release outcome could not be read")
	}
	return auditStatus(row)
}

func applied(row *table.PromptReleaseAudit, meta auditReplay, alias *artifactv1.AliasResponse) bool {
	return alias != nil && alias.Target != nil && alias.Revision > row.FromAliasRevision &&
		alias.Revision-1 == row.FromAliasRevision && alias.Target.ID == meta.TargetID &&
		alias.Target.Sequence == row.ToVersion
}

// RunReconciler scans expired pending releases until the service context ends.
func (s *Controller) RunReconciler(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := s.ReconcileExpired(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "Release reconciliation failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Controller) ReconcileExpired(ctx context.Context) error {
	const eligible = "status = 'pending' AND lease_until < NOW()"
	var rows []table.PromptReleaseAudit
	if err := s.db.WithContext(ctx).
		Where(eligible).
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
		change := s.db.WithContext(ctx).Model(row).Where(eligible).
			Where("request_fingerprint = ?", row.RequestFingerprint).Updates(fields)
		if change.Error != nil {
			failures = append(failures, change.Error)
		}
		if change.RowsAffected == 1 && fields["status"] == "unknown" {
			slog.WarnContext(
				ctx,
				"Release requires manual resolution",
				"auditID",
				row.ID,
				"alias",
				row.Alias,
			)
		}
	}
	return errors.Join(failures...)
}

func (s *Controller) reconcile(
	ctx context.Context,
	row *table.PromptReleaseAudit,
	meta auditReplay,
) (map[string]any, error) {
	asset, err := table.GetPromptAsset(ctx, s.db, row.TenantID, &row.ProjectID, row.AssetID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return map[string]any{"status": "unknown", "lease_until": nil}, nil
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
			"status":              "unknown",
			"lease_until":         nil,
			"request_fingerprint": meta.encode(),
		}, nil
	}
	if current.Revision == row.FromAliasRevision && sameTarget(row.FromVersion, current.Target) {
		meta.Failure = &auditFailure{
			Status:  409,
			Code:    "ReleaseFailed",
			Message: "The alias update did not take effect",
		}
		return terminalFields("failed", nil, meta), nil
	}
	if meta.TargetID == "" && current.Target != nil && current.Target.Sequence == row.ToVersion {
		// Older audit records store the target number without the remote ID.
		v, err := s.versionByNumber(r, row.ToVersion)
		if err == nil {
			meta.TargetID = v.ID
		}
	}
	if applied(row, meta, current) {
		return terminalFields("succeeded", &current.Revision, meta), nil
	}
	return map[string]any{"status": "unknown", "lease_until": nil, "request_fingerprint": meta.encode()}, nil
}

func sameTarget(previous *int64, target *artifactv1.VersionIdentity) bool {
	if previous == nil || target == nil {
		return previous == nil && target == nil
	}
	return *previous == target.Sequence
}
