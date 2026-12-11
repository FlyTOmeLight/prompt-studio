package promptv1

import (
	"context"
	"errors"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// RenderText renders a resolved text prompt and attaches its provenance to the active span.
func (p *ResolveResponse) RenderText(
	ctx context.Context,
	defaults, variables map[string]any,
) (string, promptspec.RenderManifest, error) {
	if p == nil || p.PromptPayload == nil {
		return "", promptspec.RenderManifest{}, errors.New("resolved prompt payload is required")
	}
	text, manifest, err := promptspec.RenderText(*p.PromptPayload, defaults, variables)
	p.record(ctx, manifest)
	return text, manifest, err
}

// RenderChat renders a resolved chat prompt and attaches its provenance to the active span.
func (p *ResolveResponse) RenderChat(
	ctx context.Context,
	defaults, variables map[string]any,
	placeholders map[string][]promptspec.RenderedMessage,
) ([]promptspec.RenderedMessage, promptspec.RenderManifest, error) {
	if p == nil || p.PromptPayload == nil {
		return nil, promptspec.RenderManifest{}, errors.New("resolved prompt payload is required")
	}
	messages, manifest, err := promptspec.RenderChat(*p.PromptPayload, defaults, variables, placeholders)
	p.record(ctx, manifest)
	return messages, manifest, err
}

// RenderText resolves a prompt and renders its text template.
func (c *Client) RenderText(
	ctx context.Context,
	req ResolveRequest,
	defaults, variables map[string]any,
	opts ...ResolveOption,
) (string, promptspec.RenderManifest, error) {
	p, err := c.Resolve(ctx, req, opts...)
	if err != nil {
		return "", promptspec.RenderManifest{}, err
	}
	return p.RenderText(ctx, defaults, variables)
}

// RenderChat resolves a prompt and renders its chat messages.
func (c *Client) RenderChat(
	ctx context.Context,
	req ResolveRequest,
	defaults, variables map[string]any,
	placeholders map[string][]promptspec.RenderedMessage,
	opts ...ResolveOption,
) ([]promptspec.RenderedMessage, promptspec.RenderManifest, error) {
	p, err := c.Resolve(ctx, req, opts...)
	if err != nil {
		return nil, promptspec.RenderManifest{}, err
	}
	return p.RenderChat(ctx, defaults, variables, placeholders)
}

func (p *ResolveResponse) record(ctx context.Context, manifest promptspec.RenderManifest) {
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return
	}
	artifactID := p.AssetID
	if uri, err := promptspec.ParseArtifactURI(p.VersionURI); err == nil {
		artifactID = uri.ArtifactID
	}
	span.SetAttributes(
		attribute.String("prompt.id", artifactID),
		attribute.String("prompt.version_uri", p.VersionURI),
		attribute.Int64("prompt.version_number", p.Number),
		attribute.String("prompt.variables_digest", manifest.VariablesDigest),
		attribute.Bool("prompt.cache_hit", p.CacheHit),
		attribute.Bool("prompt.fallback_used", p.FallbackUsed),
	)
}
