package promptv1

import (
	"context"
	"net/http"

	"resty.dev/v3"
)

// AgentRollout changes a user-owned Agent's canary with revision checking.
func (c *Client) AgentRollout(ctx context.Context, in AgentRolloutRequest) (*AgentRolloutResponse, error) {
	return studioCall[AgentRolloutResponse](ctx, c, in.TenantID, in.ProjectID, http.MethodPost,
		"/v1/prompts/{id}/agent-rollout", func(r *resty.Request) {
			r.SetPathParam("id", in.AssetID).SetHeader(HeaderIdempotencyKey, in.IdempotencyKey).SetBody(in)
		})
}

// GetPromptMetrics returns usage grouped by prompt, agent version and routing bucket.
func (c *Client) GetPromptMetrics(ctx context.Context, in GetPromptMetricsRequest) (*PromptMetricsResponse, error) {
	return studioCall[PromptMetricsResponse](ctx, c, in.TenantID, in.ProjectID, http.MethodGet,
		"/v1/prompts/{id}/metrics", func(r *resty.Request) {
			r.SetPathParam("id", in.AssetID)
			for name, value := range map[string]string{"agentID": in.AgentID, "since": in.Since, "until": in.Until} {
				if value != "" {
					r.SetQueryParam(name, value)
				}
			}
		})
}
