package prompt

import (
	"encoding/json"
	"net/url"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"

	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func (s *Service) resolveSelector(r *request, input promptv1.VersionSelector) (*artifactv1.VersionResponse, error) {
	if (input.VersionNumber == nil) == (input.Alias == nil) {
		return nil, invalid("Provide exactly one version number or alias")
	}
	if input.VersionNumber != nil {
		return s.versionByNumber(r, *input.VersionNumber)
	}
	if !input.Alias.Valid() {
		return nil, invalid("alias must be staging, preview or production")
	}
	resolved, err := s.artifact.Resolve(r.ctx, r.identity, &artifactv1.ResolveRequest{
		URI: artifactURI(r.asset) + "/aliases/" + url.PathEscape(string(*input.Alias)),
	})
	if err != nil {
		return nil, artifactError(err)
	}
	if resolved.Version == nil || resolved.Artifact.ID != r.asset.ArtifactID ||
		resolved.Artifact.TenantID != r.identity.TenantID ||
		!sameProject(
			resolved.Artifact.ProjectID,
			r.identity.ProjectID,
		) || resolved.Artifact.Type != artifactType(promptv1.AssetKindPrompt) ||
		resolved.Artifact.UserID != nil {
		return nil, failure(
			503,
			promptv1.CodeArtifactStoreUnavailable,
			"Artifact Store returned an invalid resolution",
		)
	}
	return resolved.Version, nil
}

func (s *Service) resolve(r *request, input promptv1.VersionSelector) (*promptv1.ProjectVersion, error) {
	if r.asset.Kind != promptv1.AssetKindPrompt {
		return nil, invalid("Only prompt assets can be resolved")
	}
	v, err := s.resolveSelector(r, input)
	if err != nil {
		return nil, err
	}
	out, err := r.versionView(v)
	return &out, err
}

func (s *Service) render(r *request, input promptv1.RenderRequest) (*promptv1.RenderResponse, error) {
	if r.asset.Kind != promptv1.AssetKindPrompt {
		return nil, invalid("Only prompt assets can be rendered")
	}
	var p *promptspec.PromptVersionPayload
	if input.DraftID != nil {
		if input.Alias != nil || input.VersionNumber != nil || *input.DraftID == "" {
			return nil, invalid("Provide exactly one draftID, version number or alias")
		}
		d, err := s.fetchDraft(r, *input.DraftID)
		if err != nil {
			return nil, err
		}
		source, err := parseSource(promptv1.AssetKindPrompt, d.Payload)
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
		v, err := s.resolveSelector(r, input.VersionSelector)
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
) (*promptv1.RenderResponse, error) {
	out := &promptv1.RenderResponse{PromptType: p.PromptType, OutputSchema: p.OutputSchema}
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
