package prompt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	av1 "github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	pv1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func evalScope(db *gorm.DB, r *request) *gorm.DB {
	return db.Model(&table.PromptEvalRun{}).
		Where("tenant_id = ? AND project_id = ? AND asset_id = ?", r.identity.TenantID, r.identity.ProjectID, r.asset.ID)
}

// Called under the asset lock, after checking force permission and reason.
func passingEval(tx *gorm.DB, r *request, in pv1.ReleaseRequest) (*uuid.UUID, error) {
	q := evalScope(tx, r).Where("version_number = ? AND status = ?", in.TargetVersion, pv1.EvalStatusPassed)
	if in.EvalRunID != nil {
		id, err := uuid.Parse(*in.EvalRunID)
		if err != nil {
			q = q.Where("FALSE")
		} else {
			q = q.Where("id = ?", id)
		}
	}
	var run table.PromptEvalRun
	err := q.Select("id").Order("created_at DESC, id DESC").Take(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if in.Force {
			return nil, nil
		}
		return nil, conflict(
			pv1.CodeEvalGateFailed,
			"Production promotion requires a passed evaluation for this version",
		)
	}
	if err != nil {
		return nil, err
	}
	return &run.ID, nil
}

func (s *Service) dataset(r *request, uri string) ([]pv1.GoldenEvalCase, error) {
	u, err := promptspec.ParseArtifactURI(uri)
	if err != nil || u.ArtifactType != "eval-dataset" || u.VersionID == "" || u.TenantID != r.identity.TenantID ||
		(u.ProjectID != "" && u.ProjectID != r.identity.ProjectID) {
		return nil, invalid("Expected an in-scope immutable eval-dataset URI")
	}
	call := *r
	if u.ProjectID != r.identity.ProjectID {
		ok, err := s.canReadScope(r, u.ProjectID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, failure(403, pv1.CodeAccessDenied, "Dataset access denied")
		}
		call.identity.ProjectID = u.ProjectID
	}
	res, err := s.artifact.Resolve(s.artCtx(&call), &av1.ResolveRequest{URI: uri})
	if err != nil {
		return nil, artifactError(err)
	}
	a, v := res.Artifact, res.Version
	if a.ID != u.ArtifactID || a.Type != u.ArtifactType || a.TenantID != u.TenantID ||
		!sameProject(a.ProjectID, u.ProjectID) ||
		a.UserID != nil ||
		v == nil ||
		v.ID != u.VersionID ||
		v.ArtifactID != a.ID ||
		v.VersionURI != uri ||
		v.State != av1.VersionReady {
		return nil, artUnavailable("Invalid dataset resolution")
	}
	var payload struct {
		Cases []pv1.GoldenEvalCase `json:"cases"`
	}
	dec := json.NewDecoder(bytes.NewReader(v.Payload))
	dec.UseNumber()
	if dec.Decode(&payload) != nil {
		return nil, invalid("Invalid dataset payload")
	}
	return payload.Cases, nil
}

func evalView(row *table.PromptEvalRun) (*pv1.EvalRunResponse, error) {
	out := &pv1.EvalRunResponse{
		ID:                 row.ID.String(),
		AssetID:            row.AssetID.String(),
		VersionNumber:      row.VersionNumber,
		VersionURI:         row.VersionURI,
		BaselineVersionURI: row.BaselineVersionURI,
		DatasetURI:         row.DatasetURI,
		Status:             row.Status,
		Source:             row.Source,
		CreatedAt:          row.CreatedAt,
		CreatedBy:          row.CreatedBy,
		FinishedAt:         row.FinishedAt,
	}
	if len(row.SummaryJSON) > 0 {
		if err := json.Unmarshal(row.SummaryJSON, &out.Summary); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func evalOutcome(row *table.PromptEvalRun) (*pv1.EvalRunResponse, error) {
	out, err := evalView(row)
	if err != nil {
		return nil, err
	}
	if out.Summary.LLMCalls > 0 && out.Summary.LLMSuccesses == 0 {
		return nil, unavailable()
	}
	return out, nil
}

func normalizeCases(cases []pv1.GoldenEvalCase) {
	for i := range cases {
		if len(cases[i].Placeholders) == 0 {
			cases[i].Placeholders = nil
		}
	}
}

func evalFingerprint(in pv1.GoldenEvalRequest) (string, error) {
	schemas := make([]string, len(in.Cases))
	for i, c := range in.Cases {
		schemas[i] = string(bytes.TrimSpace(c.ExpectedSchema))
	}
	return digest(struct {
		Request        pv1.GoldenEvalRequest `json:"request"`
		ExpectedSchema []string              `json:"expectedSchema"`
	}{Request: in, ExpectedSchema: schemas})
}

func (s *Service) runGoldenEval(
	r *request,
	path pv1.VersionPath,
	in pv1.GoldenEvalRequest,
) (*pv1.EvalRunResponse, error) {
	if s.llm == nil {
		return nil, unavailable()
	}
	n, err := positive(path.Number)
	if err != nil {
		return nil, err
	}
	if r.asset.Kind != pv1.AssetKindPrompt || (in.DatasetURI == "") == (in.Cases == nil) {
		return nil, invalid("A prompt and exactly one of cases or datasetURI are required")
	}
	normalizeCases(in.Cases)
	fp, err := evalFingerprint(in)
	if err != nil {
		return nil, err
	}
	db := s.db.WithContext(r.ctx)
	replay := func() (*pv1.EvalRunResponse, error) {
		var existing table.PromptEvalRun
		if err := evalScope(db, r).Where("request_key = ?", r.requestKey).Take(&existing).Error; err != nil {
			return nil, err
		}
		if existing.VersionNumber != n || existing.RequestFingerprint != fp {
			return nil, keyMismatch("another evaluation")
		}
		if existing.Status == pv1.EvalStatusRunning {
			return storedEval(db, existing.ID)
		}
		return evalOutcome(&existing)
	}
	if prev, err := replay(); !errors.Is(err, gorm.ErrRecordNotFound) {
		return prev, err
	}
	if in.Model == "" {
		in.Model = s.llm.DefaultModel()
	}
	if !s.llm.Allows(in.Model) {
		return nil, invalid("Model required and must be allowed")
	}
	if in.DatasetURI != "" {
		in.Cases, err = s.dataset(r, in.DatasetURI)
		if err != nil {
			return nil, err
		}
		normalizeCases(in.Cases)
	}
	grades, err := prepareCases(in.Cases)
	if err != nil {
		return nil, err
	}
	target, err := s.resolve(r, pv1.VersionSelector{VersionNumber: &n})
	if err != nil {
		return nil, err
	}
	row := table.PromptEvalRun{
		TenantID:           r.identity.TenantID,
		ProjectID:          r.identity.ProjectID,
		AssetID:            r.asset.ID,
		VersionNumber:      n,
		VersionURI:         target.VersionURI,
		Source:             pv1.EvalSourceGoldenSet,
		Status:             pv1.EvalStatusRunning,
		RequestKey:         &r.requestKey,
		RequestFingerprint: fp,
		CreatedBy:          r.identity.ActorID,
	}
	if in.DatasetURI != "" {
		row.DatasetURI = &in.DatasetURI
	}
	var baseline *pv1.ProjectVersion
	if in.BaselineVersion != nil {
		baseline, err = s.resolve(r, pv1.VersionSelector{VersionNumber: in.BaselineVersion})
		if err != nil {
			return nil, err
		}
		row.BaselineVersionURI = &baseline.VersionURI
	}
	// Reserve the key before any billable call. Do not hold a transaction during inference.
	if err := db.Raw("SELECT clock_timestamp()").Scan(&row.CreatedAt).Error; err != nil {
		return nil, err
	}
	row.LeaseUntil = new(row.CreatedAt.Add(evalLeaseDuration))
	res := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return replay()
	}
	model := pv1.PlaygroundModelSpec{Model: in.Model, Temperature: in.Temperature, MaxTokens: in.MaxTokens}
	summary := pv1.EvalSummary{Model: in.Model, PassThreshold: 1}
	if in.PassThreshold != nil {
		summary.PassThreshold = *in.PassThreshold
	}
	evalCtx, stop := s.maintainEvalLease(r.ctx, row.ID)
	defer stop()
	budget := renderBudget(maxRenderedRequestBytes)
	summary.Results = s.gradeCases(evalCtx, target, in.Cases, grades, model, &budget, &summary)
	var baseResults []pv1.EvalCaseResult
	if baseline != nil {
		baseResults = s.gradeCases(evalCtx, baseline, in.Cases, grades, model, &budget, &summary)
	}
	row.Status = summarize(&summary, baseResults)
	row.SummaryJSON, err = json.Marshal(summary)
	if err != nil {
		return nil, err
	}
	// Finish a reserved run even if the caller disconnected mid-inference.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancel()
	return finishEval(s.db.WithContext(ctx), &row)
}

func (s *Service) getEvalRun(r *request, in pv1.GetEvalRunRequest) (*pv1.EvalRunResponse, error) {
	id, err := uuid.Parse(in.EvalID)
	if err != nil {
		return nil, notFound("Evaluation")
	}
	var row table.PromptEvalRun
	if err := evalScope(s.db.WithContext(r.ctx), r).Where("id = ?", id).Take(&row).Error; err != nil {
		return nil, err
	}
	return evalView(&row)
}

func (s *Service) listVersionEvals(r *request, in pv1.ListVersionEvalsRequest) (*pv1.ListVersionEvalsResponse, error) {
	n, err := positive(in.Number)
	if err != nil {
		return nil, err
	}
	db := evalScope(s.db.WithContext(r.ctx), r).Where("version_number = ?", n)
	type cursor struct {
		CreatedAt time.Time
		ID        uuid.UUID
	}
	if in.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(in.Cursor)
		var c cursor
		if err != nil || json.Unmarshal(raw, &c) != nil || c.CreatedAt.IsZero() || c.ID == uuid.Nil {
			return nil, invalid("Invalid evaluation cursor")
		}
		db = db.Where("(created_at,id) < (?,?)", c.CreatedAt, c.ID)
	}
	rows, more, err := pageRows[table.PromptEvalRun](
		db.Select("id,asset_id,version_number,version_uri,baseline_version_uri,dataset_uri,source,status,created_by,created_at,finished_at,summary_json - 'results' AS summary_json").
			Order("created_at DESC, id DESC"),
		in.Limit,
	)
	if err != nil {
		return nil, err
	}
	out := &pv1.ListVersionEvalsResponse{Items: make([]pv1.EvalRunResponse, len(rows))}
	for i := range rows {
		item, err := evalView(&rows[i])
		if err != nil {
			return nil, err
		}
		item.Summary.Results = nil
		out.Items[i] = *item
	}
	if more {
		last := rows[len(rows)-1]
		raw, _ := json.Marshal(cursor{CreatedAt: last.CreatedAt, ID: last.ID})
		out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return out, nil
}
