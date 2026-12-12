package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/FlyTOmeLight/server-go/constants"

	pv1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

type AgenticConfig struct {
	Endpoint      string
	ServiceAPIKey string
	Timeout       time.Duration
}

func (cfg AgenticConfig) Validate() error {
	if cfg.Endpoint == "" {
		return nil
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" ||
		u.ForceQuery ||
		u.Fragment != "" {
		return errors.New("AgenticKit.Endpoint must be an absolute HTTP(S) URL")
	}
	if cfg.Timeout < 0 {
		return errors.New("AgenticKit.Timeout must be non-negative")
	}
	if strings.ContainsAny(cfg.ServiceAPIKey, " \r\n\t") {
		return errors.New("invalid AgenticKit.ServiceAPIKey")
	}
	return nil
}

type Agentic struct {
	endpoint, serviceKey string
	http                 *http.Client
}

func NewAgentic(cfg AgenticConfig) (*Agentic, error) {
	if err := cfg.Validate(); err != nil || cfg.Endpoint == "" {
		return nil, err
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 15 * time.Second
	}
	return &Agentic{
		endpoint:   strings.TrimRight(cfg.Endpoint, "/"),
		serviceKey: cfg.ServiceAPIKey,
		http: &http.Client{
			Timeout:       cfg.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

type AgenticPromptSpec struct {
	ArtifactURI string          `json:"artifactURI"`
	Defaults    *map[string]any `json:"defaults,omitempty"`
}

type RolloutUpdate struct {
	ExpectedRolloutRevision    int64                        `json:"expectedRolloutRevision"`
	CanaryWeight               int                          `json:"canaryWeight"`
	CreateCanaryFromPublished  bool                         `json:"createCanaryFromPublished,omitempty"`
	PromptOverride             *AgenticPromptSpec           `json:"promptOverride,omitempty"`
	SubAgentPromptOverrides    map[string]AgenticPromptSpec `json:"subAgentPromptOverrides,omitempty"`
	PromoteCanary              bool                         `json:"promoteCanary,omitempty"`
	ForceMigrateActiveSessions bool                         `json:"forceMigrateActiveSessions,omitempty"`
}

type RolloutResult struct {
	Agent            pv1.AgentRolloutState `json:"agent"`
	MigratedSessions int64                 `json:"migratedSessions"`
}

// Reject redirects and never expose upstream errors, which may echo credentials.
func (c *Agentic) do(req *http.Request, requestID string, out any) *pv1.ErrorResponse {
	if requestID != "" {
		req.Header.Set(constants.HeaderRequestID, requestID)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return agenticError(503)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return agenticError(res.StatusCode)
	}
	const maxBody = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || len(raw) > maxBody || json.Unmarshal(raw, out) != nil {
		return agenticError(503)
	}
	return nil
}

func agenticError(status int) *pv1.ErrorResponse {
	switch status {
	case 401, 403:
		return &pv1.ErrorResponse{
			Status:  status,
			Code:    pv1.CodeAccessDenied,
			Message: "Agentic Kit access denied",
		}
	case 404:
		return &pv1.ErrorResponse{
			Status:  404,
			Code:    pv1.CodeResourceNotFound,
			Message: "Agentic Kit resource not found",
		}
	case 409:
		return &pv1.ErrorResponse{
			Status:  409,
			Code:    pv1.CodeRevisionConflict,
			Message: "Agent rollout revision conflict",
		}
	case 408, 429: // Outcome uncertain.
	default:
		if status >= 400 && status < 500 {
			return &pv1.ErrorResponse{
				Status:  400,
				Code:    pv1.CodeInvalidParameter,
				Message: "Invalid Agentic Kit request",
			}
		}
	}
	return &pv1.ErrorResponse{Status: 503, Code: pv1.CodeAgenticKitUnavailable, Message: "Agentic Kit unavailable"}
}

func (c *Agentic) UpdateAgentRollout(
	ctx context.Context,
	userBearer, tenantID, projectID, requestID, agentID string,
	in RolloutUpdate,
) (*RolloutResult, *pv1.ErrorResponse) {
	if c == nil {
		return nil, agenticError(503)
	}
	if userBearer == "" || tenantID == "" {
		return nil, agenticError(403)
	}
	body, err := json.Marshal(in)
	if err != nil {
		return nil, agenticError(400)
	}
	endpoint := c.endpoint + "/v1/agents/" + url.PathEscape(agentID) + "/rollout"
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, agenticError(503)
	}
	req.Header.Set(constants.HeaderContentType, "application/json")
	req.Header.Set(constants.HeaderAuthorization, userBearer)
	req.Header.Set(constants.HeaderTenantID, tenantID)
	if projectID != "" {
		req.Header.Set(constants.HeaderProjectID, projectID)
	}
	var out RolloutResult
	if api := c.do(req, requestID, &out); api != nil {
		return nil, api
	}
	if out.Agent.ID != agentID || out.Agent.RolloutRevision != in.ExpectedRolloutRevision+1 {
		return nil, agenticError(503)
	}
	return &out, nil
}

type MetricsQuery struct {
	ArtifactID, AgentID, Since, Until string
}

func (c *Agentic) GetPromptMetrics(
	ctx context.Context,
	tenantID, projectID, actorID, requestID string,
	q MetricsQuery,
) ([]pv1.PromptMetricGroup, *pv1.ErrorResponse) {
	if c == nil || c.serviceKey == "" || tenantID == "" || actorID == "" || q.ArtifactID == "" {
		return nil, agenticError(503)
	}
	params := url.Values{"artifactID": {q.ArtifactID}}
	for name, value := range map[string]string{"agentID": q.AgentID, "since": q.Since, "until": q.Until} {
		if value != "" {
			params.Set(name, value)
		}
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		c.endpoint+"/internal/v1/metrics/prompts?"+params.Encode(),
		nil,
	)
	if err != nil {
		return nil, agenticError(503)
	}
	req.Header.Set(constants.HeaderAuthorization, "Bearer "+c.serviceKey)
	req.Header.Set(constants.HeaderImpersonateTenantID, tenantID)
	req.Header.Set(constants.HeaderImpersonateUserID, actorID)
	if projectID != "" {
		req.Header.Set(constants.HeaderImpersonateProjectID, projectID)
	}
	var out struct {
		Items []pv1.PromptMetricGroup `json:"items"`
	}
	if api := c.do(req, requestID, &out); api != nil {
		if api.Status == http.StatusUnauthorized {
			return nil, agenticError(503)
		}
		return nil, api
	}
	if out.Items == nil {
		return nil, agenticError(503)
	}
	for _, item := range out.Items {
		if item.ArtifactID != q.ArtifactID || q.AgentID != "" && item.AgentID != q.AgentID {
			return nil, agenticError(503)
		}
	}
	return out.Items, nil
}
