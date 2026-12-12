package prompt

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	pv1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func unavailable() error {
	return failure(503, pv1.CodeLLMUnavailable, "LLM not configured or unavailable")
}

func checkTarget(t pv1.PlaygroundTarget) error {
	if t.AssetID == "" {
		if t.PromptSource == nil ||
			(t.PromptType != promptspec.TypeText && t.PromptType != promptspec.TypeChat) ||
			t.VersionNumber != nil ||
			t.Alias != nil ||
			t.DraftID != nil {
			return invalid("Inline targets require promptType and promptSource only")
		}
		return nil
	}
	selectors := 0
	if t.VersionNumber != nil && *t.VersionNumber > 0 {
		selectors++
	} else if t.VersionNumber != nil {
		return invalid("Invalid version number")
	}
	if t.Alias != nil {
		if !t.Alias.Valid() {
			return invalid("Invalid alias")
		}
		selectors++
	}
	if t.DraftID != nil {
		if *t.DraftID == "" {
			return invalid("Empty draft ID")
		}
		selectors++
	}
	if selectors != 1 || t.PromptType != "" || t.PromptSource != nil {
		return invalid("Select one version, alias or draft per asset")
	}
	return nil
}

func (s *Service) targetSource(r request, t pv1.PlaygroundTarget) (*promptspec.PromptVersionPayload, error) {
	if t.AssetID != "" {
		id, err := uuid.Parse(t.AssetID)
		if err != nil {
			return nil, notFound("Asset")
		}
		r.asset, err = r.loadAsset(s.db, id)
		if err != nil {
			return nil, err
		}
		var in pv1.RenderRequest
		in.VersionNumber, in.Alias, in.DraftID = t.VersionNumber, t.Alias, t.DraftID
		return s.renderSource(&r, in)
	}
	r.asset = &table.PromptAsset{Kind: pv1.AssetKindPrompt, PromptType: &t.PromptType}
	if _, err := r.validateSource(pv1.DraftSource{PromptSource: t.PromptSource}); err != nil {
		return nil, err
	}
	p, err := s.compilePrompt(&r, *t.PromptSource, "")
	if err != nil {
		return nil, err
	}
	return &p, nil
}

const (
	maxRenderedPromptBytes  = 256 << 10
	maxRenderedRequestBytes = 1 << 20
)

// Reserve serialized input in request order before starting parallel calls.
// Each model receives a separate copy, and baselines share the case budget.
type renderBudget int

func (remaining *renderBudget) render(
	p *promptspec.PromptVersionPayload, variables map[string]any,
	slots map[string][]promptspec.RenderedMessage, userInput string, models []pv1.PlaygroundModelSpec,
) ([]promptspec.RenderedMessage, promptspec.RenderManifest, error) {
	var zero promptspec.RenderManifest
	if p.PromptType == promptspec.TypeText && len(slots) != 0 {
		return nil, zero, invalid("placeholders are available only for chat prompts")
	}
	copies := max(1, len(models))
	limit := min(maxRenderedPromptBytes, int(*remaining)/copies)
	if len(userInput) > limit {
		return nil, zero, invalid("User input exceeds rendered prompt byte limit")
	}
	messages, manifest, err := promptspec.RenderBounded(*p, nil, variables, slots, limit-len(userInput))
	if err != nil {
		return nil, zero, err
	}
	if p.PromptType == promptspec.TypeText && userInput != "" {
		messages = append(messages, promptspec.RenderedMessage{Role: promptspec.RoleUser, Content: userInput})
	}
	raw, err := json.Marshal(struct {
		Messages []promptspec.RenderedMessage `json:"messages"`
		Schema   map[string]any               `json:"schema,omitempty"`
	}{Messages: messages, Schema: p.OutputSchema})
	if err != nil {
		return nil, zero, err
	}
	if len(raw) > limit {
		return nil, zero, invalid("Rendered prompt exceeds byte limit")
	}
	size := len(raw)
	if len(models) > 0 {
		// Playground repeats the rendered text and manifest in every cell.
		preview := pv1.PlaygroundCell{RenderedMessages: messages, Manifest: &manifest}
		if p.PromptType == promptspec.TypeText {
			preview.RenderedText = &messages[0].Content
		}
		encoded, err := json.Marshal(preview)
		if err != nil {
			return nil, zero, err
		}
		size = max(size, len(encoded))
		if size > int(*remaining)/copies {
			return nil, zero, invalid("Rendered matrix exceeds byte limit")
		}
	}
	*remaining -= renderBudget(size * copies)
	return messages, manifest, nil
}

func renderError(err error) string {
	if e, ok := errors.AsType[*promptspec.Error](err); ok {
		return e.Message
	}
	if e, ok := errors.AsType[*pv1.ErrorResponse](err); ok {
		return e.Message
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "Asset not found"
	}
	return "Rendering failed"
}

// Each worker writes only its assigned indices, preserving request order.
func (s *Service) parallel(ctx context.Context, n int, fn func(int)) {
	var wg sync.WaitGroup
	count := min(n, s.llm.Concurrency())
	for i := range count {
		wg.Go(func() {
			for j := i; j < n && ctx.Err() == nil; j += count {
				fn(j)
			}
		})
	}
	wg.Wait()
}

func (s *Service) runPlayground(r *request, in pv1.PlaygroundRunRequest) (*pv1.PlaygroundRunResponse, error) {
	if s.llm == nil {
		return nil, unavailable()
	}
	if len(in.Models) == 0 {
		in.Models = []pv1.PlaygroundModelSpec{{Model: s.llm.DefaultModel()}}
	}
	for _, m := range in.Models {
		if !s.llm.Allows(m.Model) {
			return nil, invalid("Model required and must be allowed")
		}
	}
	for _, t := range in.Targets {
		if err := checkTarget(t); err != nil {
			return nil, err
		}
	}
	// Both dimensions are limited to four at binding time.
	cells := make([]pv1.PlaygroundCell, len(in.Targets)*len(in.Models))
	schemas := make([]map[string]any, len(in.Targets))
	budget := renderBudget(maxRenderedRequestBytes)
	for i, t := range in.Targets {
		base := pv1.PlaygroundCell{TargetIndex: i, TargetLabel: cmp.Or(t.Label, fmt.Sprintf("Target %d", i+1))}
		p, err := s.targetSource(*r, t)
		if err == nil {
			var manifest promptspec.RenderManifest
			base.RenderedMessages, manifest, err = budget.render(
				p,
				in.Variables,
				in.Placeholders,
				in.UserInput,
				in.Models,
			)
			if err == nil {
				base.Manifest = &manifest
				if p.PromptType == promptspec.TypeText {
					base.RenderedText = &base.RenderedMessages[0].Content
				}
				schemas[i] = p.OutputSchema
			}
		}
		if err != nil {
			base.Error = renderError(err)
		}
		for j, m := range in.Models {
			base.Model = m.Model
			cells[i*len(in.Models)+j] = base
		}
	}
	s.parallel(r.ctx, len(cells), func(i int) {
		c := &cells[i]
		if c.Error != "" {
			return
		}
		result, err := s.llm.Complete(
			r.ctx,
			in.Models[i%len(in.Models)],
			c.RenderedMessages,
			schemas[c.TargetIndex],
		)
		c.LatencyMS = result.LatencyMS
		if err != nil {
			c.Error = pv1.CodeLLMUnavailable
			return
		}
		c.Output, c.FinishReason = result.Output, result.FinishReason
		c.PromptTokens, c.CompletionTokens, c.TotalTokens = result.PromptTokens, result.CompletionTokens, result.TotalTokens
	})
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	for _, c := range cells {
		if c.Error != pv1.CodeLLMUnavailable {
			return &pv1.PlaygroundRunResponse{Cells: cells}, nil
		}
	}
	return nil, unavailable()
}
