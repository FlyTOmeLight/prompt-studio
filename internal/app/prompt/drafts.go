package prompt

import (
	"encoding/json"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
)

type draftSource struct {
	PromptSource  *promptspec.PromptSourcePayload  `json:"promptSource,omitempty"`
	SnippetSource *promptspec.SnippetSourcePayload `json:"snippetSource,omitempty"`
}

type draftSummary struct {
	DraftID   string    `json:"draftID"`
	Revision  int64     `json:"revision"`
	CreatedBy string    `json:"createdBy,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type draftResponse struct {
	draftSummary
	draftSource
	AssetID string `json:"assetID"`
	Kind    string `json:"kind"`
}

type draftAnnotations struct {
	CreatedBy string `json:"createdBy"`
}

var placeholderName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)

func (r *request) draftPath(id string) artifactv1.DraftPath {
	return artifactv1.DraftPath{ArtifactPath: r.path(), DraftID: id}
}

func (s *Controller) fetchDraft(r *request, id string) (*artifactv1.DraftResponse, error) {
	if id == "" || utf8.RuneCountInString(id) > 64 {
		return nil, invalid("Invalid draftID")
	}
	return s.artifact.GetDraft(r.ctx, r.identity, &artifactv1.GetDraftRequest{DraftPath: r.draftPath(id)})
}

func parseSource(kind string, payload json.RawMessage) (draftSource, error) {
	var source draftSource
	var err error
	if kind == kindPrompt {
		source.PromptSource = new(promptspec.PromptSourcePayload)
		err = json.Unmarshal(payload, source.PromptSource)
	} else {
		source.SnippetSource = new(promptspec.SnippetSourcePayload)
		err = json.Unmarshal(payload, source.SnippetSource)
	}
	if err != nil || len(payload) == 0 {
		return draftSource{}, failure(
			503,
			"ArtifactStoreUnavailable",
			"Artifact Store returned invalid draft content",
		)
	}
	return source, nil
}

func (r *request) validateSource(source draftSource) (json.RawMessage, error) {
	var value any
	if p := source.PromptSource; p != nil && source.SnippetSource == nil && r.asset.Kind == kindPrompt {
		if r.asset.PromptType == nil || (p.PromptType != "" && string(p.PromptType) != *r.asset.PromptType) ||
			(p.SchemaVersion != "" && p.SchemaVersion != promptspec.PromptSchemaVersion) ||
			(p.TemplateSyntax != "" && p.TemplateSyntax != promptspec.TemplateSyntax) {
			return nil, invalid("Prompt source does not match asset type or schema version")
		}
		p.SchemaVersion, p.TemplateSyntax = promptspec.PromptSchemaVersion, promptspec.TemplateSyntax
		p.PromptType = promptspec.PromptType(*r.asset.PromptType)
		if p.PromptType == promptspec.TypeText && p.OutputSchema != nil {
			return nil, invalid("text prompts cannot specify outputSchema")
		}
		if err := promptspec.ValidateVariablesSchema(p.VariablesSchema); err != nil {
			return nil, err
		}
		if p.PromptType == promptspec.TypeText {
			if len(p.Body.Messages) != 0 {
				return nil, invalid("text prompts cannot contain messages")
			}
		}
		if p.PromptType == promptspec.TypeChat && (len(p.Body.Messages) == 0 || p.Body.Template != "") {
			return nil, invalid("chat prompts require body.messages")
		}
		for _, message := range p.Body.Messages {
			switch message.Role {
			case promptspec.RoleSystem, promptspec.RoleUser, promptspec.RoleAssistant:
				if message.Name != "" || message.Required {
					return nil, invalid(
						"Only chat placeholders can declare a name or required flag",
					)
				}
			case promptspec.RolePlaceholder:
				if !placeholderName.MatchString(message.Name) || message.Template != "" {
					return nil, invalid("Chat placeholders require a valid name")
				}
			default:
				return nil, invalid("Invalid chat message role")
			}
		}
		if err := validateRecommendedModel(p.RecommendedModel); err != nil {
			return nil, err
		}
		for _, ref := range p.Snippets {
			if err := promptspec.ValidateSnippetRefURI(
				ref.ArtifactURI,
				r.identity.TenantID,
				r.identity.ProjectID,
				false,
			); err != nil {
				return nil, err
			}
		}
		value = p
	} else if v := source.SnippetSource; v != nil && source.PromptSource == nil && r.asset.Kind == kindSnippet {
		if (v.SchemaVersion != "" && v.SchemaVersion != promptspec.SnippetSchemaVersion) ||
			v.Category == "" || utf8.RuneCountInString(v.Category) > 64 || v.Content == "" {
			return nil, invalid("Invalid snippet source")
		}
		v.SchemaVersion = promptspec.SnippetSchemaVersion
		if _, err := promptspec.CompileSnippet(*v, ""); err != nil {
			return nil, err
		}
		value = v
	} else {
		return nil, invalid("Provide one source matching the asset kind")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, invalid("Source cannot be encoded as JSON")
	}
	if len(encoded) > 256<<10 {
		return nil, failure(413, "PayloadTooLarge", "Draft payload exceeds 256 KiB")
	}
	if err := promptspec.ScanSecrets(string(encoded)); err != nil {
		return nil, err
	}
	return encoded, nil
}

func validateRecommendedModel(model map[string]any) error {
	if model == nil {
		return nil
	}
	var parameters struct {
		Temperature *float64 `json:"temperature"`
		TopP        *float64 `json:"topP"`
		MaxTokens   *int64   `json:"maxTokens"`
	}
	body, err := json.Marshal(model)
	if err != nil || json.Unmarshal(body, &parameters) != nil ||
		(parameters.Temperature != nil && (*parameters.Temperature < 0 || *parameters.Temperature > 2)) ||
		(parameters.TopP != nil && (*parameters.TopP < 0 || *parameters.TopP > 1)) ||
		(parameters.MaxTokens != nil && *parameters.MaxTokens < 1) {
		return invalid("Invalid recommendedModel parameters")
	}
	return nil
}

func draftSummaryView(d *artifactv1.DraftResponse) draftSummary {
	var a draftAnnotations
	_ = json.Unmarshal(d.Annotations, &a)
	return draftSummary{DraftID: d.ID, Revision: d.Revision, CreatedBy: a.CreatedBy, UpdatedAt: d.UpdatedAt}
}

func (r *request) draftView(d *artifactv1.DraftResponse) (draftResponse, error) {
	source, err := parseSource(r.asset.Kind, d.Payload)
	return draftResponse{
		draftSummary: draftSummaryView(d),
		draftSource:  source,
		Kind:         r.asset.Kind,
		AssetID:      r.asset.ID.String(),
	}, err
}

func (s *Controller) createDraft(r *request) (any, error) {
	if err := r.writable(); err != nil {
		return nil, err
	}
	var input struct {
		draftSource
		SourceVersionNumber *int64 `json:"sourceVersionNumber"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	if input.SourceVersionNumber != nil {
		if *input.SourceVersionNumber < 1 || input.PromptSource != nil || input.SnippetSource != nil {
			return nil, invalid("Provide sourceVersionNumber or one inline source")
		}
		v, err := s.versionByNumber(r, *input.SourceVersionNumber)
		if err != nil {
			return nil, err
		}
		source, err := parseSource(r.asset.Kind, v.Payload)
		if err != nil {
			return nil, err
		}
		// Remove the frozen digests. Drafts contain source references only.
		if source.PromptSource != nil {
			for name, ref := range source.PromptSource.Snippets {
				ref.ContentDigest = ""
				source.PromptSource.Snippets[name] = ref
			}
		}
		input.draftSource = source
	}
	payload, err := r.validateSource(input.draftSource)
	if err != nil {
		return nil, err
	}
	annotations, err := json.Marshal(draftAnnotations{CreatedBy: r.identity.ActorID})
	if err != nil {
		return nil, err
	}
	draft, err := s.artifact.CreateDraft(r.ctx, r.identity, &artifactv1.CreateDraftRequest{
		ArtifactPath: r.path(), RequestKey: r.key(), Payload: payload, Annotations: annotations,
	})
	if err != nil {
		return nil, draftError(err)
	}
	return r.draftView(draft)
}

func (s *Controller) getDraft(r *request) (any, error) {
	d, err := s.fetchDraft(r, r.http.Param("draftID"))
	if err != nil {
		return nil, draftError(err)
	}
	return r.draftView(d)
}

func (s *Controller) listDrafts(r *request) (any, error) {
	p, err := page(r)
	if err != nil {
		return nil, err
	}
	// The upstream list omits annotations.createdBy, so each item needs one
	// detail lookup. Cap the page to bound those calls and preserve its cursor.
	p.Limit = min(p.Limit, 20)
	drafts, err := s.artifact.ListDrafts(
		r.ctx,
		r.identity,
		&artifactv1.ListDraftsRequest{ArtifactPath: r.path(), PageQuery: p},
	)
	if err != nil {
		return nil, draftError(err)
	}
	out := listResponse[draftSummary]{
		Items:      make([]draftSummary, 0, len(drafts.Items)),
		NextCursor: drafts.NextCursor,
	}
	for _, d := range drafts.Items {
		full, err := s.fetchDraft(r, d.ID)
		if isMissing(err) {
			continue
		}
		if err != nil {
			return nil, draftError(err)
		}
		out.Items = append(out.Items, draftSummaryView(full))
	}
	return out, nil
}

func (s *Controller) updateDraft(r *request) (any, error) {
	if err := r.writable(); err != nil {
		return nil, err
	}
	var input struct {
		draftSource
		ExpectedRevision int64 `json:"expectedRevision"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	if input.ExpectedRevision < 1 {
		return nil, invalid("expectedRevision must be positive")
	}
	path := r.draftPath(r.http.Param("draftID"))
	if utf8.RuneCountInString(path.DraftID) > 64 {
		return nil, invalid("Invalid draftID")
	}
	payload, err := r.validateSource(input.draftSource)
	if err != nil {
		return nil, err
	}
	current, err := s.fetchDraft(r, path.DraftID)
	if err != nil {
		return nil, draftError(err)
	}
	draft, err := s.artifact.UpdateDraft(r.ctx, r.identity, &artifactv1.UpdateDraftRequest{
		DraftPath: path, RequestKey: r.key(), Payload: payload, Annotations: current.Annotations,
		ExpectedRevision: &input.ExpectedRevision, Files: []artifactv1.FileReference{},
	})
	if err != nil {
		return nil, draftError(err)
	}
	return r.draftView(&draft.Draft)
}

func (s *Controller) deleteDraft(r *request) (any, error) {
	revision, err := positive(r.http.Query("expectedRevision"))
	if err != nil {
		return nil, err
	}
	path := r.draftPath(r.http.Param("draftID"))
	if utf8.RuneCountInString(path.DraftID) > 64 {
		return nil, invalid("Invalid draftID")
	}
	if err := s.artifact.DeleteDraft(r.ctx, r.identity, &artifactv1.DeleteDraftRequest{
		DraftPath: path, ExpectedRevision: &revision,
	}); err != nil {
		return nil, draftError(err)
	}
	return nil, nil
}
