package client

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"

	pv1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

type LLMConfig struct {
	BaseURL        string
	APIKey         string
	DefaultModel   string
	AllowedModels  []string
	Timeout        time.Duration
	MaxConcurrency int
}

func (c LLMConfig) Validate() error {
	if c.Timeout < 0 || c.MaxConcurrency < 0 {
		return errors.New("LLM.Timeout and LLM.MaxConcurrency must be non-negative")
	}
	if c.BaseURL != "" {
		u, err := url.Parse(c.BaseURL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" ||
			strings.ContainsAny(c.BaseURL, "?#") {
			return errors.New("LLM.BaseURL must be an absolute HTTP(S) URL")
		}
	}
	return nil
}

type LLMClient struct {
	cfg   LLMConfig
	http  *http.Client
	slots chan struct{}
}

func NewLLM(cfg LLMConfig) (*LLMClient, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.BaseURL == "" {
		return nil, nil
	}
	cfg.AllowedModels = slices.Clone(cfg.AllowedModels)
	cfg.MaxConcurrency = cmp.Or(cfg.MaxConcurrency, 4)
	return &LLMClient{cfg: cfg, slots: make(chan struct{}, cfg.MaxConcurrency), http: &http.Client{
		Timeout: cmp.Or(
			cfg.Timeout,
			time.Minute,
		),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (c *LLMClient) DefaultModel() string { return c.cfg.DefaultModel }

func (c *LLMClient) Concurrency() int { return c.cfg.MaxConcurrency }

func (c *LLMClient) Allows(model string) bool {
	return strings.TrimSpace(model) != "" && !strings.ContainsRune(model, 0) &&
		(len(c.cfg.AllowedModels) == 0 || slices.Contains(c.cfg.AllowedModels, model))
}

type LLMResult struct {
	Attempted                                   bool // True only once a request reaches the HTTP client.
	Output, Model, FinishReason                 string
	PromptTokens, CompletionTokens, TotalTokens int
	LatencyMS                                   int64
}

var errInference = errors.New("LLM inference failed")

// Complete bounds concurrent calls across all requests. Never return upstream error bodies or URLs.
func (c *LLMClient) Complete(
	ctx context.Context,
	model pv1.PlaygroundModelSpec,
	messages []promptspec.RenderedMessage,
	schema map[string]any,
) (out LLMResult, err error) {
	if !c.Allows(model.Model) {
		return out, errInference
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return out, ctx.Err()
	}
	start := time.Now()
	defer func() { out.LatencyMS = time.Since(start).Milliseconds() }()
	body := map[string]any{"model": model.Model, "messages": messages}
	if model.Temperature != nil {
		body["temperature"] = *model.Temperature
	}
	if model.MaxTokens != nil {
		body["max_tokens"] = *model.MaxTokens
	}
	if model.TopP != nil {
		body["top_p"] = *model.TopP
	}
	if schema != nil {
		body["response_format"] = map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": "prompt_output", "strict": true, "schema": schema},
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return out, errInference
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		strings.TrimRight(c.cfg.BaseURL, "/")+"/chat/completions",
		bytes.NewReader(raw),
	)
	if err != nil {
		return out, errInference
	}
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	out.Attempted = true
	resp, err := c.http.Do(req)
	if err != nil {
		return out, errInference
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, errInference
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit {
		return out, errInference
	}
	var result struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content *string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			Prompt     int `json:"prompt_tokens"`
			Completion int `json:"completion_tokens"`
			Total      int `json:"total_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &result) != nil || len(result.Choices) == 0 ||
		result.Choices[0].Message.Content == nil {
		return out, errInference
	}
	choice := result.Choices[0]
	return LLMResult{
		Attempted:        true,
		Output:           *choice.Message.Content,
		Model:            cmp.Or(result.Model, model.Model),
		FinishReason:     choice.FinishReason,
		PromptTokens:     result.Usage.Prompt,
		CompletionTokens: result.Usage.Completion,
		TotalTokens:      result.Usage.Total,
	}, nil
}
