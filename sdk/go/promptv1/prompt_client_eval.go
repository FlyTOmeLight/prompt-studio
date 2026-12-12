package promptv1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/FlyTOmeLight/server-go/constants"
	"github.com/FlyTOmeLight/server-go/sdk"
	"resty.dev/v3"
)

func studioCall[T any](
	ctx context.Context,
	c *Client,
	tenant, project, method, path string,
	setup func(*resty.Request),
) (*T, error) {
	if strings.TrimSpace(tenant) == "" {
		return nil, errors.New("tenant ID required")
	}
	c.mu.Lock()
	if c.lifetime.Err() != nil {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	c.calls.Add(1)
	c.mu.Unlock()
	defer c.calls.Done()
	timeout := c.timeout
	if method == http.MethodPost {
		timeout = c.inferenceTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(c.lifetime, cancel)
	defer stop()
	r := c.http.R().
		SetContext(ctx).
		SetAuthToken(c.credential).
		SetHeader(constants.HeaderTenantID, tenant).
		SetResponseDoNotParse(true)
	if project != "" {
		r.SetHeader(constants.HeaderProjectID, project)
	}
	setup(r)
	resp, err := r.Execute(method, path)
	if err != nil {
		return nil, err
	}
	raw := resp.RawResponse
	defer raw.Body.Close()
	if raw.StatusCode != http.StatusOK {
		return nil, sdk.DecodeError(raw.StatusCode, raw.Body)
	}
	var out T
	if err := json.NewDecoder(raw.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RunPlayground executes the matrix in target-major order.
func (c *Client) RunPlayground(ctx context.Context, in PlaygroundRunRequest) (*PlaygroundRunResponse, error) {
	return studioCall[PlaygroundRunResponse](
		ctx,
		c,
		in.TenantID,
		in.ProjectID,
		http.MethodPost,
		"/v1/playground/run",
		func(r *resty.Request) { r.SetBody(in) },
	)
}

// RunGoldenEval replays a prior request when its idempotency key and inputs match.
func (c *Client) RunGoldenEval(ctx context.Context, in GoldenEvalRequest) (*EvalRunResponse, error) {
	return studioCall[EvalRunResponse](
		ctx,
		c,
		in.TenantID,
		in.ProjectID,
		http.MethodPost,
		"/v1/prompts/{id}/versions/{number}/evals/golden",
		func(r *resty.Request) {
			r.SetPathParam("id", in.AssetID).
				SetPathParam("number", strconv.FormatInt(in.VersionNumber, 10)).
				SetHeader(HeaderIdempotencyKey, in.IdempotencyKey).
				SetBody(in)
		},
	)
}

// ListVersionEvals returns a page of summaries, newest first.
func (c *Client) ListVersionEvals(ctx context.Context, in ListVersionEvalsRequest) (*ListVersionEvalsResponse, error) {
	return studioCall[ListVersionEvalsResponse](
		ctx,
		c,
		in.TenantID,
		in.ProjectID,
		http.MethodGet,
		"/v1/prompts/{id}/versions/{number}/evals",
		func(r *resty.Request) {
			r.SetPathParam("id", in.AssetID).SetPathParam("number", in.Number)
			if in.Limit != 0 {
				r.SetQueryParam("limit", strconv.Itoa(in.Limit))
			}
			if in.Cursor != "" {
				r.SetQueryParam("cursor", in.Cursor)
			}
		},
	)
}

// GetEvalRun includes the individual case results.
func (c *Client) GetEvalRun(ctx context.Context, in GetEvalRunRequest) (*EvalRunResponse, error) {
	return studioCall[EvalRunResponse](
		ctx,
		c,
		in.TenantID,
		in.ProjectID,
		http.MethodGet,
		"/v1/prompts/{id}/evals/{evalID}",
		func(r *resty.Request) {
			r.SetPathParam("id", in.AssetID).SetPathParam("evalID", in.EvalID)
		},
	)
}
