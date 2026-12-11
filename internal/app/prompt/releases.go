package prompt

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
)

var environments = [...]string{"staging", "preview", "production"}

func validAlias(alias string) bool {
	return alias == "staging" || alias == "preview" || alias == "production"
}

type aliasEntry struct {
	Alias         string     `json:"alias"`
	Revision      int64      `json:"revision"`
	VersionNumber *int64     `json:"versionNumber"`
	VersionID     *string    `json:"versionID"`
	VersionURI    *string    `json:"versionURI"`
	UpdatedAt     *time.Time `json:"updatedAt"`
}

func (s *Controller) readAlias(r *request, name string) (*artifactv1.AliasResponse, error) {
	return s.artifact.GetAlias(r.ctx, r.identity, &artifactv1.GetAliasRequest{
		AliasPath: artifactv1.AliasPath{ArtifactPath: r.path(), Name: name}, IncludeDeleted: true,
	})
}

func (s *Controller) aliasState(r *request, name string) (*artifactv1.AliasResponse, error) {
	a, err := s.readAlias(r, name)
	var missing *client.ErrAliasNotFound
	if errors.As(err, &missing) {
		return &artifactv1.AliasResponse{Name: name, ArtifactID: r.asset.ArtifactID}, nil
	}
	if err != nil {
		return nil, artifactError(err)
	}
	if a.ArtifactID != r.asset.ArtifactID || a.Name != name || a.Revision < 1 ||
		(a.Target != nil && (a.Target.ArtifactID != r.asset.ArtifactID || a.Target.Sequence < 1 || a.Target.ID == "")) {
		return nil, failure(503, "ArtifactStoreUnavailable", "Artifact Store returned an invalid alias")
	}
	return a, nil
}

func (s *Controller) aliasEntries(r *request) ([]aliasEntry, error) {
	out := make([]aliasEntry, 0, len(environments))
	for _, name := range environments {
		state, err := s.aliasState(r, name)
		if err != nil {
			return nil, err
		}
		entry := aliasEntry{Alias: name, Revision: state.Revision}
		if state.Target != nil {
			entry.VersionNumber, entry.VersionID, entry.VersionURI = &state.Target.Sequence, &state.Target.ID, &state.Target.VersionURI
		}
		out = append(out, entry)
	}
	return out, nil
}

func (s *Controller) listAliases(r *request) (any, error) {
	if r.asset.Kind != kindPrompt {
		return nil, invalid("Only prompt assets have aliases")
	}
	items, err := s.aliasEntries(r)
	if err != nil {
		return nil, err
	}
	audits, err := s.latestSuccessfulReleases(r, []uuid.UUID{r.asset.ID})
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].UpdatedAt = audits[r.asset.ID][items[i].Alias].ResolvedAt
	}
	return listResponse[aliasEntry]{Items: items}, nil
}

type successfulRelease struct {
	AssetID    uuid.UUID
	Alias      string
	ToVersion  int64
	ResolvedAt *time.Time
}

func (s *Controller) latestSuccessfulReleases(
	r *request,
	ids []uuid.UUID,
) (map[uuid.UUID]map[string]successfulRelease, error) {
	out := make(map[uuid.UUID]map[string]successfulRelease, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []successfulRelease
	err := s.db.WithContext(r.ctx).Model(&table.PromptReleaseAudit{}).
		Select("DISTINCT ON (asset_id, alias) asset_id, alias, to_version, resolved_at").
		Where("tenant_id = ? AND project_id = ? AND asset_id IN ? AND status = ?", r.identity.TenantID, r.identity.ProjectID, ids, "succeeded").
		Order("asset_id, alias, resolved_at DESC NULLS LAST, created_at DESC, id DESC").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if out[row.AssetID] == nil {
			out[row.AssetID] = make(map[string]successfulRelease)
		}
		out[row.AssetID][row.Alias] = row
	}
	return out, nil
}

type compatibilityIssue struct {
	Code    string `json:"code"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

type compatibility struct {
	CurrentVersion  *int64               `json:"currentVersion"`
	TargetVersion   int64                `json:"targetVersion"`
	Compatible      bool                 `json:"compatible"`
	BreakingChanges []compatibilityIssue `json:"breakingChanges"`
	Warnings        []compatibilityIssue `json:"warnings"`
}

func compatibilityIssues(in []promptspec.CompatibilityIssue) []compatibilityIssue {
	out := make([]compatibilityIssue, 0, len(in))
	for _, issue := range in {
		out = append(out, compatibilityIssue{Code: issue.Code, Field: issue.Path, Message: issue.Message})
	}
	return out
}

func (s *Controller) compatibility(
	r *request,
	alias *artifactv1.AliasResponse,
	target *artifactv1.VersionResponse,
) (compatibility, error) {
	out := compatibility{
		Compatible:      true,
		TargetVersion:   target.Sequence,
		BreakingChanges: []compatibilityIssue{},
		Warnings:        []compatibilityIssue{},
	}
	to, err := r.versionView(target)
	if err != nil {
		return out, err
	}
	if alias.Target == nil {
		return out, nil
	}
	v, err := s.versionByID(r, alias.Target.ID)
	if err != nil {
		return out, err
	}
	from, err := r.versionView(v)
	if err != nil {
		return out, err
	}
	out.CurrentVersion = &from.Number
	result := promptspec.CheckCompatibility(*from.PromptPayload, *to.PromptPayload)
	out.Compatible = result.Compatible
	out.BreakingChanges, out.Warnings = compatibilityIssues(
		result.BreakingChanges,
	), compatibilityIssues(
		result.Warnings,
	)
	return out, nil
}

func (s *Controller) previewCompatibility(r *request) (any, error) {
	name := r.http.Param("alias")
	if r.asset.Kind != kindPrompt || !validAlias(name) {
		return nil, invalid("Use a release alias on a prompt asset")
	}
	var input struct {
		TargetVersion int64 `json:"targetVersion"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	target, err := s.versionByNumber(r, input.TargetVersion)
	if err != nil {
		return nil, err
	}
	alias, err := s.aliasState(r, name)
	if err != nil {
		return nil, err
	}
	return s.compatibility(r, alias, target)
}

type releaseInput struct {
	TargetVersion int64  `json:"targetVersion"`
	Force         bool   `json:"force"`
	Reason        string `json:"reason"`
}

type auditResponse struct {
	ID                uuid.UUID  `json:"id"`
	TenantID          string     `json:"tenantID"`
	ProjectID         string     `json:"projectID"`
	AssetID           uuid.UUID  `json:"assetID"`
	Alias             string     `json:"alias"`
	Action            string     `json:"action"`
	Status            string     `json:"status"`
	LeaseUntil        *time.Time `json:"leaseUntil"`
	FromVersion       *int64     `json:"fromVersion"`
	FromAliasRevision int64      `json:"fromAliasRevision"`
	ToVersion         int64      `json:"toVersion"`
	ToAliasRevision   *int64     `json:"toAliasRevision"`
	Force             bool       `json:"force"`
	Reason            string     `json:"reason"`
	ResolutionReason  string     `json:"resolutionReason,omitempty"`
	ActorID           string     `json:"actorID"`
	RequestKey        string     `json:"requestKey"`
	CreatedAt         time.Time  `json:"createdAt"`
	ResolvedAt        *time.Time `json:"resolvedAt"`
}

// The M1 audit schema has no dedicated columns for replay metadata. Keep the
// immutable request digest and the outcome details together in its text column.
type auditReplay struct {
	Fingerprint           string
	TargetID              string        `json:",omitempty"`
	Failure               *auditFailure `json:",omitempty"`
	Checks                int           `json:",omitempty"`
	ResolutionKey         string        `json:",omitempty"`
	ResolutionFingerprint string        `json:",omitempty"`
	ResolutionReason      string        `json:",omitempty"`
	ResolverID            string        `json:",omitempty"`
}

type auditFailure struct {
	Status        int
	Code, Message string
}

func (m auditReplay) encode() string {
	// This record contains only strings and integers.
	out, _ := json.Marshal(m)
	return string(out)
}

func replayMeta(row *table.PromptReleaseAudit) auditReplay {
	var m auditReplay
	if json.Unmarshal([]byte(row.RequestFingerprint), &m) != nil {
		m.Fingerprint = row.RequestFingerprint
	}
	return m
}

func auditView(a *table.PromptReleaseAudit) auditResponse {
	return auditResponse{
		ID:                a.ID,
		TenantID:          a.TenantID,
		ProjectID:         a.ProjectID,
		AssetID:           a.AssetID,
		Alias:             a.Alias,
		Action:            a.Action,
		Status:            a.Status,
		LeaseUntil:        a.LeaseUntil,
		FromVersion:       a.FromVersion,
		FromAliasRevision: a.FromAliasRevision,
		ToVersion:         a.ToVersion,
		ToAliasRevision:   a.ToAliasRevision,
		Force:             a.Force,
		Reason:            a.Reason,
		ResolutionReason:  replayMeta(a).ResolutionReason,
		ActorID:           a.ActorID,
		RequestKey:        a.RequestKey,
		CreatedAt:         a.CreatedAt,
		ResolvedAt:        a.ResolvedAt,
	}
}

func auditStatus(a *table.PromptReleaseAudit) (any, error) {
	switch a.Status {
	case "succeeded":
		return auditView(a), nil
	case "failed":
		if failed := replayMeta(a).Failure; failed != nil {
			return nil, artifactFailure(failed.Status, failed.Code, failed.Message)
		}
		return nil, failure(409, "RevisionConflict", "Release was closed as failed")
	case "pending":
		return nil, failure(409, "ReleaseOperationPending", "A release is pending")
	case "unknown":
		return nil, failure(503, "ReleaseOutcomeUnknown", "A release requires manual resolution")
	default:
		return nil, errors.New("invalid release audit state")
	}
}

func replayAudit(row *table.PromptReleaseAudit, fingerprint string) (any, error) {
	if replayMeta(row).Fingerprint != fingerprint {
		return nil, failure(
			409,
			"IdempotentParameterMismatch",
			"Idempotency-Key was used for a different release",
		)
	}
	return auditStatus(row)
}

func (s *Controller) auditScope(r *request) *gorm.DB {
	return s.db.WithContext(r.ctx).Model(&table.PromptReleaseAudit{}).
		Where("tenant_id = ? AND project_id = ? AND asset_id = ?", r.identity.TenantID, r.identity.ProjectID, r.asset.ID)
}

func (s *Controller) release(action string) operation {
	return func(r *request) (any, error) {
		name := r.http.Param("alias")
		if r.asset.Kind != kindPrompt || !validAlias(name) {
			return nil, invalid("Use a release alias on a prompt asset")
		}
		var input releaseInput
		if err := readJSON(r, &input); err != nil {
			return nil, err
		}
		if input.TargetVersion < 1 || utf8.RuneCountInString(input.Reason) > 512 ||
			((action == "rollback" || input.Force) && strings.TrimSpace(input.Reason) == "") {
			return nil, invalid(
				"targetVersion must be positive and rollback or force requires a nonempty reason",
			)
		}
		manageChecked := input.Force || (name == "production" && r.asset.ProdRequireAdmin)
		if manageChecked {
			if err := s.requireManage(r); err != nil {
				return nil, err
			}
		}
		key := r.key()
		fingerprint, err := digest(input)
		if err != nil {
			return nil, err
		}
		previous, err := table.GetPromptReleaseAuditByRequestKey(
			r.ctx,
			s.db,
			r.identity.TenantID,
			r.identity.ProjectID,
			key,
		)
		if err == nil {
			return replayAudit(previous, fingerprint)
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		if err := r.writable(); err != nil {
			return nil, err
		}

		var inflight table.PromptReleaseAudit
		err = s.auditScope(r).Where("alias = ? AND status IN ('pending','unknown')", name).Take(&inflight).Error
		if err == nil {
			if inflight.RequestKey == key {
				return replayAudit(&inflight, fingerprint)
			}
			return auditStatus(&inflight)
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		target, err := s.versionByNumber(r, input.TargetVersion)
		if err != nil {
			return nil, err
		}
		current, err := s.aliasState(r, name)
		if err != nil {
			return nil, err
		}
		if name == "production" && current.Target != nil {
			result, err := s.compatibility(r, current, target)
			if err != nil {
				return nil, err
			}
			if !result.Compatible && !input.Force {
				api := failure(
					409,
					"SchemaIncompatible",
					"Target version is incompatible with the live version",
				)
				api.details = map[string]any{
					"breakingChanges": result.BreakingChanges,
					"warnings":        result.Warnings,
				}
				return nil, api
			}
		} else if _, err := r.versionView(target); err != nil {
			return nil, err
		}

		// An archive may have committed remotely before its local write failed.
		remote, err := s.artifact.GetArtifact(
			r.ctx,
			r.identity,
			&artifactv1.GetArtifactRequest{ArtifactPath: r.path()},
		)
		if err != nil {
			return nil, artifactError(err)
		}
		if remote.ID != r.asset.ArtifactID {
			return nil, failure(503, "ArtifactStoreUnavailable", "Artifact Store returned an invalid asset")
		}
		if remote.State == artifactv1.ArtifactArchived {
			s.backfillArchivedAt(r.ctx, r.asset.ID, remote.UpdatedAt)
			return nil, failure(409, "ArtifactArchived", "Asset is archived")
		}
		if remote.State != artifactv1.ArtifactActive {
			return nil, failure(503, "ArtifactStoreUnavailable", "Artifact Store returned an invalid asset")
		}
		row := table.PromptReleaseAudit{
			ID:                uuid.New(),
			TenantID:          r.identity.TenantID,
			ProjectID:         r.identity.ProjectID,
			AssetID:           r.asset.ID,
			Alias:             name,
			Action:            action,
			Status:            "pending",
			FromAliasRevision: current.Revision,
			ToVersion:         target.Sequence,
			Force:             input.Force,
			Reason:            input.Reason,
			ActorID:           r.identity.ActorID,
			RequestKey:        key,
		}
		if current.Target != nil {
			row.FromVersion = &current.Target.Sequence
		}
		meta := auditReplay{Fingerprint: fingerprint, TargetID: target.ID}
		row.RequestFingerprint = meta.encode()
		var inserted bool
		permissionChanged := errors.New("production manage requirement changed")
		insert := func(tx *gorm.DB) error {
			first, second := archiveLockKeys(r.asset.ID)
			var available bool
			if err := tx.Raw("SELECT pg_try_advisory_xact_lock_shared(?, ?)", first, second).
				Scan(&available).
				Error; err != nil {
				return err
			}
			if !available {
				return failure(409, "ReleaseOperationPending", "Asset archival is in progress")
			}
			var asset table.PromptAsset
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Take(&asset, "id = ?", r.asset.ID).
				Error; err != nil {
				return err
			}
			if asset.ArchivedAt != nil {
				return failure(409, "ArtifactArchived", "Asset is archived")
			}
			if !manageChecked && name == "production" && asset.ProdRequireAdmin {
				return permissionChanged
			}
			var now time.Time
			if err := tx.Raw("SELECT clock_timestamp()").Scan(&now).Error; err != nil {
				return err
			}
			until := now.Add(client.ReleaseLeaseDuration)
			row.CreatedAt, row.LeaseUntil = now, &until
			create := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
			inserted = create.RowsAffected == 1
			return create.Error
		}
		db := s.db.WithContext(r.ctx)
		err = db.Transaction(insert)
		if errors.Is(err, permissionChanged) {
			if err := s.requireManage(r); err != nil {
				return nil, err
			}
			manageChecked = true
			err = db.Transaction(insert)
		}
		if err != nil {
			return nil, err
		}
		if !inserted {
			previous, err = table.GetPromptReleaseAuditByRequestKey(
				r.ctx,
				s.db,
				r.identity.TenantID,
				r.identity.ProjectID,
				key,
			)
			if err == nil {
				return replayAudit(previous, fingerprint)
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, err
			}
			err = s.auditScope(r).
				Where("alias = ? AND status IN ('pending','unknown')", name).
				Take(&inflight).
				Error
			if err == nil {
				return auditStatus(&inflight)
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, err
			}
			return nil, failure(
				409,
				"ReleaseOperationPending",
				"Another release acquired the alias; retry with the same key",
			)
		}
		return s.putRelease(r, &row, meta)
	}
}

type auditCursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

func (s *Controller) listAudits(r *request) (any, error) {
	p, err := page(r)
	if err != nil {
		return nil, err
	}
	db := s.auditScope(r)
	if alias, ok := r.http.GetQuery("alias"); ok {
		if !validAlias(alias) {
			return nil, invalid("Invalid release alias")
		}
		db = db.Where("alias = ?", alias)
	}
	if p.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(p.Cursor)
		var cursor auditCursor
		if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.CreatedAt.IsZero() ||
			cursor.ID == uuid.Nil {
			return nil, invalid("Invalid audit cursor")
		}
		db = db.Where("(created_at,id) < (?,?)", cursor.CreatedAt, cursor.ID)
	}
	var rows []table.PromptReleaseAudit
	if err := db.Order("created_at DESC, id DESC").Limit(p.Limit + 1).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := listResponse[auditResponse]{Items: make([]auditResponse, 0, len(rows))}
	if len(rows) > p.Limit {
		rows = rows[:p.Limit]
		last := rows[len(rows)-1]
		raw, err := json.Marshal(auditCursor{CreatedAt: last.CreatedAt, ID: last.ID})
		if err != nil {
			return nil, err
		}
		out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	for i := range rows {
		out.Items = append(out.Items, auditView(&rows[i]))
	}
	return out, nil
}

func (s *Controller) resolveAudit(r *request) (any, error) {
	id, err := uuid.Parse(r.http.Param("auditID"))
	if err != nil {
		return nil, notFound("Audit")
	}
	var input struct {
		Status          string `json:"resolvedStatus"`
		ToAliasRevision *int64 `json:"toAliasRevision"`
		Reason          string `json:"reason"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	if (input.Status != "succeeded" && input.Status != "failed") ||
		(input.ToAliasRevision != nil && *input.ToAliasRevision < 0) ||
		strings.TrimSpace(input.Reason) == "" || utf8.RuneCountInString(input.Reason) > 512 {
		return nil, invalid("Provide a terminal status, nonempty reason and an optional nonnegative revision")
	}
	fingerprint, err := digest(input)
	if err != nil {
		return nil, err
	}
	key := r.key()
	var row table.PromptReleaseAudit
	err = s.db.WithContext(r.ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("tenant_id = ? AND project_id = ? AND asset_id = ? AND id = ?", r.identity.TenantID, r.identity.ProjectID, r.asset.ID, id).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Take(&row).
			Error; err != nil {
			return err
		}
		meta := replayMeta(&row)
		if meta.ResolutionKey == key {
			if meta.ResolutionFingerprint != fingerprint {
				return failure(
					409,
					"IdempotentParameterMismatch",
					"Idempotency-Key was used for a different resolution",
				)
			}
			return nil
		}
		if row.Status != "unknown" {
			return failure(409, "RevisionConflict", "Only unknown releases can be manually resolved")
		}
		meta.ResolutionKey, meta.ResolutionFingerprint, meta.ResolutionReason, meta.ResolverID = key, fingerprint, input.Reason, r.identity.ActorID
		if err := tx.Model(&row).
			Updates(terminalFields(input.Status, input.ToAliasRevision, meta)).
			Error; err != nil {
			return err
		}
		return tx.Take(&row, "id = ?", id).Error
	})
	if err != nil {
		return nil, err
	}
	return auditView(&row), nil
}
