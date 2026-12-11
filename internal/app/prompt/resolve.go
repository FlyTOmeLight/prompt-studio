package prompt

import (
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
)

type versionSelector struct {
	VersionNumber *int64  `json:"versionNumber"`
	Alias         *string `json:"alias"`
}

func (s *Controller) resolveSelector(r *request, input versionSelector) (*artifactv1.VersionResponse, error) {
	if (input.VersionNumber == nil) == (input.Alias == nil) {
		return nil, invalid("Provide exactly one version number or alias")
	}
	if input.VersionNumber != nil {
		return s.versionByNumber(r, *input.VersionNumber)
	}
	if !validAlias(*input.Alias) {
		return nil, invalid("alias must be staging, preview or production")
	}
	resolved, err := s.artifact.Resolve(r.ctx, r.identity, &artifactv1.ResolveRequest{
		URI: artifactURI(r.asset) + "/aliases/" + url.PathEscape(*input.Alias),
	})
	if err != nil {
		return nil, artifactError(err)
	}
	if resolved.Version == nil || resolved.Artifact.ID != r.asset.ArtifactID ||
		resolved.Artifact.TenantID != r.identity.TenantID || resolved.Artifact.ProjectID == nil ||
		*resolved.Artifact.ProjectID != r.identity.ProjectID || resolved.Artifact.Type != kindPrompt ||
		resolved.Artifact.UserID != nil {
		return nil, failure(503, "ArtifactStoreUnavailable", "Artifact Store returned an invalid resolution")
	}
	return resolved.Version, nil
}

func (s *Controller) resolve(r *request) (any, error) {
	if r.asset.Kind != kindPrompt {
		return nil, invalid("Only prompt assets can be resolved")
	}
	var input versionSelector
	if r.http.Request.Method == http.MethodGet {
		values := r.http.Request.URL.Query()
		if raw, ok := values["alias"]; ok {
			if len(raw) != 1 {
				return nil, invalid("Provide one alias")
			}
			input.Alias = &raw[0]
		}
		rawVersion := values["version"]
		if len(rawVersion) != 0 {
			if len(rawVersion) != 1 {
				return nil, invalid("Provide one version")
			}
			n, err := positive(rawVersion[0])
			if err != nil {
				return nil, err
			}
			input.VersionNumber = &n
		}
	} else if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	v, err := s.resolveSelector(r, input)
	if err != nil {
		return nil, err
	}
	return r.versionView(v)
}

type renderResponse struct {
	PromptType      promptspec.PromptType         `json:"promptType"`
	SystemPrompt    *string                       `json:"systemPrompt,omitempty"`
	Messages        *[]promptspec.RenderedMessage `json:"messages,omitempty"`
	OutputSchema    map[string]any                `json:"outputSchema,omitempty"`
	VariablesDigest string                        `json:"variablesDigest"`
	Manifest        promptspec.RenderManifest     `json:"manifest"`
}

func (s *Controller) render(r *request) (any, error) {
	if r.asset.Kind != kindPrompt {
		return nil, invalid("Only prompt assets can be rendered")
	}
	var input struct {
		versionSelector
		DraftID      *string                                 `json:"draftID"`
		Variables    map[string]any                          `json:"variables"`
		Placeholders map[string][]promptspec.RenderedMessage `json:"placeholders"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	var p *promptspec.PromptVersionPayload
	if input.DraftID != nil {
		if input.Alias != nil || input.VersionNumber != nil || *input.DraftID == "" {
			return nil, invalid("Provide exactly one draftID, version number or alias")
		}
		d, err := s.fetchDraft(r, *input.DraftID)
		if err != nil {
			return nil, draftError(err)
		}
		source, err := parseSource(kindPrompt, d.Payload)
		if err != nil {
			return nil, err
		}
		compiled, err := s.compile(r, source, "")
		if err != nil {
			return nil, err
		}
		p = new(promptspec.PromptVersionPayload)
		if err := json.Unmarshal(compiled, p); err != nil {
			return nil, err
		}
	} else {
		v, err := s.resolveSelector(r, input.versionSelector)
		if err != nil {
			return nil, err
		}
		view, err := r.versionView(v)
		if err != nil {
			return nil, err
		}
		p = view.PromptPayload
	}
	return renderPayload(p, input.Variables, input.Placeholders)
}

func renderPayload(
	p *promptspec.PromptVersionPayload,
	variables map[string]any,
	placeholders map[string][]promptspec.RenderedMessage,
) (renderResponse, error) {
	out := renderResponse{PromptType: p.PromptType, OutputSchema: p.OutputSchema}
	var err error
	if p.PromptType == promptspec.TypeText {
		if placeholders != nil {
			return out, invalid("placeholders are available only for chat prompts")
		}
		var text string
		text, out.Manifest, err = promptspec.RenderText(*p, nil, variables)
		out.SystemPrompt = &text
	} else {
		var messages []promptspec.RenderedMessage
		messages, out.Manifest, err = promptspec.RenderChat(*p, nil, variables, placeholders)
		out.Messages = &messages
	}
	out.VariablesDigest = out.Manifest.VariablesDigest
	return out, err
}
