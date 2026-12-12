package prompt

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	pv1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

// time.Parse also accepts offsets such as +24:00 and +00:60.
var metricsTimestamp = regexp.MustCompile(
	`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`,
)

func parseMetricsTime(raw string) (time.Time, error) {
	if !metricsTimestamp.MatchString(raw) {
		return time.Time{}, errors.New("invalid RFC3339 timestamp")
	}
	return time.Parse(time.RFC3339Nano, raw)
}

func (s *Service) getPromptMetrics(r *request, in pv1.GetPromptMetricsRequest) (*pv1.PromptMetricsResponse, error) {
	if r.asset.Kind != pv1.AssetKindPrompt {
		return nil, invalid("Metrics require a prompt asset")
	}
	// Both time.Parse and Agentic Kit require uppercase RFC3339 designators.
	in.Since, in.Until = strings.ToUpper(in.Since), strings.ToUpper(in.Until)
	until := time.Now().UTC()
	var err error
	if in.Until != "" {
		until, err = parseMetricsTime(in.Until)
		if err != nil {
			return nil, invalid("until must be RFC3339")
		}
	} else {
		in.Until = until.Format(time.RFC3339Nano)
	}
	if in.Since == "" {
		in.Since = until.Add(-7 * 24 * time.Hour).Format(time.RFC3339Nano)
	}
	since, err := parseMetricsTime(in.Since)
	if err != nil || !since.Before(until) {
		return nil, invalid("since must be RFC3339 and before until")
	}
	id := r.identity
	items, api := s.agentic.GetPromptMetrics(
		r.ctx,
		id.TenantID,
		id.ProjectID,
		id.ActorID,
		id.RequestID,
		client.MetricsQuery{
			ArtifactID: r.asset.ArtifactID, AgentID: in.AgentID, Since: in.Since, Until: in.Until,
		},
	)
	if api != nil {
		return nil, api
	}
	return &pv1.PromptMetricsResponse{
		AssetID:    r.asset.ID.String(),
		ArtifactID: r.asset.ArtifactID,
		Since:      in.Since,
		Until:      in.Until,
		Items:      items,
	}, nil
}

func validateRollout(in pv1.AgentRolloutRequest) error {
	rollback := in.Action == pv1.ReleaseActionAgentCanaryRollback
	switch {
	case strings.TrimSpace(in.AgentID) != in.AgentID || in.AgentID == "." || in.AgentID == ".." || strings.ContainsAny(in.AgentID, "/\\\x00"):
		return invalid("Invalid Agent ID")
	case strings.ContainsRune(in.Reason, '\x00'):
		return invalid("Invalid rollout reason")
	case (rollback || in.Force) && strings.TrimSpace(in.Reason) == "":
		return invalid("rollback or force requires a nonempty reason")
	case !rollback && in.ForceMigrateActiveSessions:
		return invalid("Only rollback can migrate active sessions")
	case in.Action != pv1.ReleaseActionAgentCanaryPromote && (in.Force || in.EvalRunID != nil):
		return invalid("force and evalRunId apply to promotion only")
	case in.Action == pv1.ReleaseActionAgentCanaryStart && in.TargetVersion == 0:
		return invalid("Starting a canary requires targetVersion")
	case in.PromptDefaults != nil && in.Action != pv1.ReleaseActionAgentCanaryStart:
		return invalid("promptDefaults apply to canary start only")
	case strings.TrimSpace(in.SubAgentName) != in.SubAgentName:
		return invalid("Invalid subAgentName")
	}
	switch in.Action {
	case pv1.ReleaseActionAgentCanaryStart, pv1.ReleaseActionAgentCanaryAdjust:
		if in.CanaryWeight < 1 {
			return invalid("Weight must be between 1 and 100")
		}
	case pv1.ReleaseActionAgentCanaryPromote, pv1.ReleaseActionAgentCanaryRollback:
		if in.CanaryWeight != 0 {
			return invalid("Promotion and rollback require zero canary weight")
		}
	default:
		return invalid("Invalid Agent rollout action")
	}
	return nil
}

// A weight change or promotion never sends a new prompt to Agentic Kit. Bind
// the eval and audit to the candidate actually installed at the CAS revision.
func (s *Service) rolloutUpdate(r *request, in *pv1.AgentRolloutRequest) (client.RolloutUpdate, error) {
	update := client.RolloutUpdate{
		ExpectedRolloutRevision:    in.ExpectedRolloutRevision,
		CanaryWeight:               in.CanaryWeight,
		ForceMigrateActiveSessions: in.ForceMigrateActiveSessions,
		PromoteCanary:              in.Action == pv1.ReleaseActionAgentCanaryPromote,
	}
	if in.Action == pv1.ReleaseActionAgentCanaryStart {
		version, err := r.versionView(s.versionByNumber(r, in.TargetVersion))
		if err != nil {
			return update, err
		}
		if in.PromptDefaults != nil && len(*in.PromptDefaults) > 0 {
			// Runtime inputs may supply the remaining required variables.
			schema := maps.Clone(version.PromptPayload.VariablesSchema)
			delete(schema, "required")
			if _, err := promptspec.MergeVariables(schema, *in.PromptDefaults, nil); err != nil {
				return update, invalid("promptDefaults do not match the target prompt variables schema")
			}
		}
		// Omission lets Agentic Kit inherit from the exact version it clones.
		override := client.AgenticPromptSpec{ArtifactURI: version.VersionURI, Defaults: in.PromptDefaults}
		update.CreateCanaryFromPublished = true
		if in.SubAgentName == "" {
			update.PromptOverride = &override
		} else {
			update.SubAgentPromptOverrides = map[string]client.AgenticPromptSpec{in.SubAgentName: override}
		}
		return update, nil
	}
	var prior table.PromptReleaseAudit
	err := s.db.WithContext(r.ctx).
		Where("tenant_id = ? AND project_id = ? AND asset_id = ? AND target_agent_id = ?", r.identity.TenantID, r.identity.ProjectID, r.asset.ID, in.AgentID).
		Where("status = ? AND to_alias_revision = ? AND action <> ?", pv1.ReleaseStatusSucceeded, in.ExpectedRolloutRevision, pv1.ReleaseActionAgentCanaryPromote).
		Take(&prior).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return update, conflict(
			pv1.CodeRevisionConflict,
			"No candidate for this prompt at the requested rollout revision",
		)
	}
	if err != nil {
		return update, err
	}
	name := replayMeta(&prior).SubAgentName
	if in.TargetVersion != 0 && in.TargetVersion != prior.ToVersion ||
		in.SubAgentName != "" && in.SubAgentName != name {
		return update, conflict(
			pv1.CodeRevisionConflict,
			"Requested target does not match the installed candidate",
		)
	}
	in.TargetVersion, in.SubAgentName = prior.ToVersion, name
	return update, nil
}

func rolloutResponse(row *table.PromptReleaseAudit) (*pv1.AgentRolloutResponse, error) {
	meta := replayMeta(row)
	audit, err := auditStatus(row, meta)
	if err != nil {
		return nil, err
	}
	out := &pv1.AgentRolloutResponse{Audit: *audit}
	if meta.Rollout != nil {
		out.Agent = &meta.Rollout.Agent
		out.MigratedSessions = &meta.Rollout.MigratedSessions
	}
	return out, nil
}

func (s *Service) agentRollout(
	r *request,
	bearer string,
	in pv1.AgentRolloutRequest,
) (*pv1.AgentRolloutResponse, error) {
	if r.asset.Kind != pv1.AssetKindPrompt || r.asset.PromptType == nil ||
		*r.asset.PromptType != promptspec.TypeText {
		return nil, invalid("Agent rollouts require a text prompt")
	}
	if err := validateRollout(in); err != nil {
		return nil, err
	}
	manageOK := in.Force || in.Action == pv1.ReleaseActionAgentCanaryPromote && r.asset.ProdRequireAdmin
	if manageOK {
		if err := s.requireManage(r); err != nil {
			return nil, err
		}
	}
	// The canonical encoder's omitempty drops {}. Omit only nil here so
	// clearing defaults cannot replay a request that inherited them.
	fp, err := digest(struct {
		pv1.AgentRolloutRequest
		PromptDefaults *map[string]any `json:"promptDefaults,omitzero"`
	}{AgentRolloutRequest: in, PromptDefaults: in.PromptDefaults})
	if err != nil {
		return nil, err
	}
	alias := pv1.ReleaseAlias("agent:" + in.AgentID)
	prior, err := s.lookupReleaseRow(r, alias, fp, true)
	if err == nil {
		return rolloutResponse(prior)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if s.agentic == nil {
		return nil, failure(503, pv1.CodeAgenticKitUnavailable, "Agentic Kit unavailable")
	}
	update, err := s.rolloutUpdate(r, &in)
	if err != nil {
		return nil, err
	}
	if api := s.checkRemoteActive(r); api != nil {
		return nil, api
	}
	meta := auditReplay{
		Fingerprint:                fp,
		ForceMigrateActiveSessions: in.ForceMigrateActiveSessions,
		SubAgentName:               in.SubAgentName,
	}
	raw, _ := json.Marshal(meta)
	id := r.identity
	row := table.PromptReleaseAudit{
		ID:                 uuid.New(),
		TenantID:           id.TenantID,
		ProjectID:          id.ProjectID,
		AssetID:            r.asset.ID,
		ActorID:            id.ActorID,
		Alias:              alias,
		Action:             in.Action,
		Status:             pv1.ReleaseStatusPending,
		FromAliasRevision:  in.ExpectedRolloutRevision,
		ToVersion:          in.TargetVersion,
		TargetAgentID:      &in.AgentID,
		CanaryWeight:       &in.CanaryWeight,
		Force:              in.Force,
		Reason:             in.Reason,
		RequestKey:         r.requestKey,
		RequestFingerprint: string(raw),
	}
	admitted, err := s.admitRelease(
		r,
		&row,
		pv1.ReleaseRequest{TargetVersion: in.TargetVersion, EvalRunID: in.EvalRunID, Force: in.Force},
		manageOK,
	)
	if err != nil {
		return nil, err
	}
	if !admitted {
		prior, err = s.lookupReleaseRow(r, alias, fp, false)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, conflict(
				pv1.CodeReleaseOperationPending,
				"Another Agent rollout acquired the lease",
			)
		}
		if err != nil {
			return nil, err
		}
		return rolloutResponse(prior)
	}
	ctx, cancel := context.WithDeadline(r.ctx, *row.LeaseUntil)
	defer cancel()
	out, api := s.agentic.UpdateAgentRollout(
		ctx,
		bearer,
		id.TenantID,
		id.ProjectID,
		id.RequestID,
		in.AgentID,
		update,
	)
	var fields map[string]any
	switch {
	case api == nil:
		meta.Rollout = out
		fields = meta.fields(pv1.ReleaseStatusSucceeded, &out.Agent.RolloutRevision)
	case api.Status >= 500:
		fields = map[string]any{"status": pv1.ReleaseStatusUnknown}
	default:
		meta.Failure = &auditFailure{Status: api.Status, Code: api.Code, Message: api.Message, Normalized: true}
		fields = meta.fields(pv1.ReleaseStatusFailed, nil)
	}
	finish, stop := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer stop()
	result := s.db.WithContext(finish).Model(&row).Where("status = ?", pv1.ReleaseStatusPending).
		Clauses(clause.Returning{}).Updates(fields)
	if result.Error != nil || result.RowsAffected != 1 {
		return nil, failure(503, pv1.CodeReleaseOutcomeUnknown, "Agent rollout result could not be recorded")
	}
	return rolloutResponse(&row)
}
