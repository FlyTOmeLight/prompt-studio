package prompt

import (
	"encoding/json"
	"net/http"
	"regexp"
	"unicode/utf8"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	serrors "github.com/FlyTOmeLight/server-go/errors"

	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

type draftAnnotations struct {
	CreatedBy string `json:"createdBy"`
}

var placeholderName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)

func (r *request) draftPath(id string) artifactv1.DraftPath {
	return artifactv1.DraftPath{ArtifactPath: r.path(), DraftID: id}
}

func (s *Service) fetchDraft(r *request, id string) (*artifactv1.DraftResponse, error) {
	if id == "" || utf8.RuneCountInString(id) > 64 {
		return nil, invalid("Invalid draftID")
	}
	draft, err := s.artifact.GetDraft(r.ctx, r.identity, &artifactv1.GetDraftRequest{DraftPath: r.draftPath(id)})
	if err != nil {
		return nil, draftError(err)
	}
	return draft, nil
}

func parseSource(kind promptv1.AssetKind, payload json.RawMessage) (promptv1.DraftSource, error) {
	var source promptv1.DraftSource
	var err error
	if kind == promptv1.AssetKindPrompt {
		source.PromptSource = new(promptspec.PromptSourcePayload)
		err = json.Unmarshal(payload, source.PromptSource)
	} else {
		source.SnippetSource = new(promptspec.SnippetSourcePayload)
		err = json.Unmarshal(payload, source.SnippetSource)
	}
	if err != nil || len(payload) == 0 {
		return promptv1.DraftSource{}, failure(
			503,
			promptv1.CodeArtifactStoreUnavailable,
			"Artifact Store returned invalid draft content",
		)
	}
	return source, nil
}

func (r *request) validateSource(source promptv1.DraftSource) (json.RawMessage, error) {
	var value any
	if p := source.PromptSource; p != nil && source.SnippetSource == nil &&
		r.asset.Kind == promptv1.AssetKindPrompt {
		if r.asset.PromptType == nil || (p.PromptType != "" && p.PromptType != *r.asset.PromptType) ||
			(p.SchemaVersion != "" && p.SchemaVersion != promptspec.PromptSchemaVersion) ||
			(p.TemplateSyntax != "" && p.TemplateSyntax != promptspec.TemplateSyntax) {
			return nil, invalid("Prompt source does not match asset type or schema version")
		}
		p.SchemaVersion, p.TemplateSyntax = promptspec.PromptSchemaVersion, promptspec.TemplateSyntax
		p.PromptType = *r.asset.PromptType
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
				true,
			); err != nil {
				return nil, err
			}
		}
		value = p
	} else if v := source.SnippetSource; v != nil && source.PromptSource == nil &&
		r.asset.Kind == promptv1.AssetKindSnippet {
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
		return nil, failure(413, promptv1.CodePayloadTooLarge, "Draft payload exceeds 256 KiB")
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

func draftSummaryView(d *artifactv1.DraftResponse) promptv1.DraftSummary {
	var a draftAnnotations
	_ = json.Unmarshal(d.Annotations, &a)
	return promptv1.DraftSummary{
		DraftID:   d.ID,
		Revision:  d.Revision,
		CreatedBy: a.CreatedBy,
		UpdatedAt: d.UpdatedAt,
	}
}

func (r *request) draftView(d *artifactv1.DraftResponse) (*promptv1.DraftResponse, error) {
	source, err := parseSource(r.asset.Kind, d.Payload)
	return &promptv1.DraftResponse{
		DraftSummary: draftSummaryView(d),
		DraftSource:  source,
		Kind:         r.asset.Kind,
		AssetID:      r.asset.ID.String(),
	}, err
}

func (s *Service) createDraft(r *request, input promptv1.CreateDraftRequest) (*promptv1.DraftResponse, error) {
	if err := r.writable(); err != nil {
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
		input.DraftSource = source
	}
	payload, err := r.validateSource(input.DraftSource)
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

func (s *Service) getDraft(r *request, path promptv1.DraftPath) (*promptv1.DraftResponse, error) {
	d, err := s.fetchDraft(r, path.DraftID)
	if err != nil {
		return nil, err
	}
	return r.draftView(d)
}

func (s *Service) listDrafts(r *request, input promptv1.ListDraftsRequest) (*promptv1.ListDraftsResponse, error) {
	p := artifactPage(input.PageQuery)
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
	out := promptv1.ListDraftsResponse{
		Items:      make([]promptv1.DraftSummary, 0, len(drafts.Items)),
		NextCursor: drafts.NextCursor,
	}
	for _, d := range drafts.Items {
		full, err := s.fetchDraft(r, d.ID)
		if serrors.IsStatusCode(err, http.StatusNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, draftSummaryView(full))
	}
	return &out, nil
}

func (s *Service) updateDraft(
	r *request,
	draftID string,
	input promptv1.UpdateDraftRequest,
) (*promptv1.DraftResponse, error) {
	if err := r.writable(); err != nil {
		return nil, err
	}
	if input.ExpectedRevision < 1 {
		return nil, invalid("expectedRevision must be positive")
	}
	path := r.draftPath(draftID)
	if utf8.RuneCountInString(path.DraftID) > 64 {
		return nil, invalid("Invalid draftID")
	}
	payload, err := r.validateSource(input.DraftSource)
	if err != nil {
		return nil, err
	}
	current, err := s.fetchDraft(r, path.DraftID)
	if err != nil {
		return nil, err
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

func (s *Service) deleteDraft(r *request, input promptv1.DeleteDraftRequest) error {
	revision, err := positive(input.ExpectedRevision)
	if err != nil {
		return err
	}
	path := r.draftPath(input.DraftID)
	if utf8.RuneCountInString(path.DraftID) > 64 {
		return invalid("Invalid draftID")
	}
	if err := s.artifact.DeleteDraft(r.ctx, r.identity, &artifactv1.DeleteDraftRequest{
		DraftPath: path, ExpectedRevision: &revision,
	}); err != nil {
		return draftError(err)
	}
	return nil
}
