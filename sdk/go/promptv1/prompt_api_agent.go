package promptv1

const (
	CodeAgenticKitUnavailable                      = "AgenticKitUnavailable"
	ReleaseActionAgentCanaryStart    ReleaseAction = "agent_canary_start"
	ReleaseActionAgentCanaryAdjust   ReleaseAction = "agent_canary_adjust"
	ReleaseActionAgentCanaryPromote  ReleaseAction = "agent_canary_promote"
	ReleaseActionAgentCanaryRollback ReleaseAction = "agent_canary_rollback"
)

// AgentRolloutRequest starts a pinned text prompt canary or changes its routing.
type AgentRolloutRequest struct {
	TenantID                   string          `json:"-"`
	ProjectID                  string          `json:"-"`
	AssetID                    string          `json:"-"`
	IdempotencyKey             string          `json:"-"`
	AgentID                    string          `json:"agentID" binding:"required,max=128"`
	Action                     ReleaseAction   `json:"action" binding:"required" enums:"agent_canary_start,agent_canary_adjust,agent_canary_promote,agent_canary_rollback"`
	ExpectedRolloutRevision    int64           `json:"expectedRolloutRevision" binding:"gte=0"`
	TargetVersion              int64           `json:"targetVersion,omitempty" binding:"gte=0"` // Required on start, inferred from the candidate on subsequent calls.
	SubAgentName               string          `json:"subAgentName,omitempty"`
	PromptDefaults             *map[string]any `json:"promptDefaults,omitempty"`             // Start only. Omit to inherit compatible defaults from the cloned Agent or sub-agent in Agentic Kit v0.21.1. Supply an object to replace them or {} to clear them.
	CanaryWeight               int             `json:"canaryWeight" binding:"min=0,max=100"` // 1–100 on start and adjust, zero on rollback and promotion.
	ForceMigrateActiveSessions bool            `json:"forceMigrateActiveSessions,omitempty"`
	Reason                     string          `json:"reason,omitempty" binding:"max=512"`
	Force                      bool            `json:"force,omitempty"`
	EvalRunID                  *string         `json:"evalRunId,omitempty"`
}

// AgentRolloutState excludes the owner's private draft from responses and audit replay.
type AgentRolloutState struct {
	ID               string `json:"id"`
	PublishedVersion int64  `json:"publishedVersion"`
	LatestVersion    int64  `json:"latestVersion"`
	CanaryVersion    *int64 `json:"canaryVersion"`
	CanaryWeight     int    `json:"canaryWeight"`
	RolloutRevision  int64  `json:"rolloutRevision"`
}

type AgentRolloutResponse struct {
	Audit            ReleaseAudit       `json:"audit"`
	Agent            *AgentRolloutState `json:"agent"`                      // May be absent on replay after manual resolution.
	MigratedSessions *int64             `json:"migratedSessions,omitempty"` // Omitted when manual resolution has no migration count.
}

type GetPromptMetricsRequest struct {
	TenantID  string `json:"-" form:"-"`
	ProjectID string `json:"-" form:"-"`
	AssetID   string `json:"-" form:"-"`
	AgentID   string `json:"agentID,omitempty" form:"agentID"`
	Since     string `json:"since,omitempty" form:"since"`
	Until     string `json:"until,omitempty" form:"until"`
}

type PromptMetricsResponse struct {
	AssetID    string              `json:"assetID"`
	ArtifactID string              `json:"artifactID"`
	Since      string              `json:"since"`
	Until      string              `json:"until"`
	Items      []PromptMetricGroup `json:"items"`
}

type PromptMetricGroup struct {
	ArtifactID     string  `json:"artifactID"`
	PromptVersion  string  `json:"promptVersion"`
	AgentID        string  `json:"agentID"`
	AgentVersion   string  `json:"agentVersion"`
	RoutingBucket  string  `json:"routingBucket"`
	RunCount       int64   `json:"runCount"`
	CompletedCount int64   `json:"completedCount"`
	FailedCount    int64   `json:"failedCount"`
	CanceledCount  int64   `json:"canceledCount"`
	SuccessRate    float64 `json:"successRate"`
	P50DurationMs  float64 `json:"p50DurationMs"`
	P95DurationMs  float64 `json:"p95DurationMs"`
	TotalTokens    int64   `json:"totalTokens"`
	TotalCostUSD   float64 `json:"totalCostUSD"`
}
