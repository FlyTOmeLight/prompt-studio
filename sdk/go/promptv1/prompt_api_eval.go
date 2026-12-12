package promptv1

import (
	"encoding/json"
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
)

const (
	CodeEvalGateFailed             = "EvalGateFailed"
	CodeLLMUnavailable             = "LLMUnavailable"
	EvalSourceGoldenSet            = "golden_set"
	EvalStatusRunning              = "running"
	EvalStatusPassed               = "passed"
	EvalStatusFailed               = "failed"
	EvalStatusError                = "error"
	EvalStatusInsufficientEvidence = "insufficient_evidence"
	GraderExactMatch               = "exact_match"
	GraderContains                 = "contains"
	GraderRegex                    = "regex"
	GraderJSONSchema               = "json_schema"
	GraderNonEmpty                 = "non_empty"
)

// PlaygroundTarget selects one stored prompt or supplies unsaved source.
type PlaygroundTarget struct {
	Label         string                          `json:"label,omitempty"`
	AssetID       string                          `json:"assetID,omitempty"`
	VersionNumber *int64                          `json:"versionNumber,omitempty"`
	Alias         *ReleaseAlias                   `json:"alias,omitempty" swaggertype:"string" enums:"staging,preview,production"`
	DraftID       *string                         `json:"draftID,omitempty"`
	PromptType    promptspec.PromptType           `json:"promptType,omitempty" enums:"text,chat"`
	PromptSource  *promptspec.PromptSourcePayload `json:"promptSource,omitempty"`
}

type PlaygroundModelSpec struct {
	Model       string   `json:"model" binding:"required"`
	Temperature *float64 `json:"temperature,omitempty" binding:"omitempty,gte=0,lte=2"`
	MaxTokens   *int     `json:"maxTokens,omitempty" binding:"omitempty,min=1"`
	TopP        *float64 `json:"topP,omitempty" binding:"omitempty,gte=0,lte=1"`
}

type PlaygroundRunRequest struct {
	TenantID     string                                  `json:"-"`
	ProjectID    string                                  `json:"-"`
	Targets      []PlaygroundTarget                      `json:"targets" binding:"required,min=1,max=4"`
	Models       []PlaygroundModelSpec                   `json:"models,omitempty" binding:"max=4,dive"`
	Variables    map[string]any                          `json:"variables,omitempty"`
	Placeholders map[string][]promptspec.RenderedMessage `json:"placeholders,omitempty"`
	UserInput    string                                  `json:"userInput,omitempty"`
}

type PlaygroundCell struct {
	TargetIndex      int                          `json:"targetIndex"`
	TargetLabel      string                       `json:"targetLabel"`
	Model            string                       `json:"model"`
	RenderedText     *string                      `json:"renderedText,omitempty"`
	RenderedMessages []promptspec.RenderedMessage `json:"renderedMessages,omitempty"`
	Output           string                       `json:"output,omitempty"`
	FinishReason     string                       `json:"finishReason,omitempty"`
	PromptTokens     int                          `json:"promptTokens"`
	CompletionTokens int                          `json:"completionTokens"`
	TotalTokens      int                          `json:"totalTokens"`
	LatencyMS        int64                        `json:"latencyMs"`
	Manifest         *promptspec.RenderManifest   `json:"manifest,omitempty"`
	Error            string                       `json:"error,omitempty"`
}

type PlaygroundRunResponse struct {
	Cells []PlaygroundCell `json:"cells"`
}

type GoldenEvalCase struct {
	ID              string                                  `json:"id" binding:"required"`
	Variables       map[string]any                          `json:"variables,omitempty"`
	Placeholders    map[string][]promptspec.RenderedMessage `json:"placeholders,omitempty"`
	UserInput       string                                  `json:"userInput,omitempty"`
	Grader          string                                  `json:"grader" binding:"required" enums:"exact_match,contains,regex,json_schema,non_empty"`
	Expected        string                                  `json:"expected,omitempty"`
	ExpectedSchema  json.RawMessage                         `json:"expectedSchema,omitempty" swaggertype:"object"`
	CaseInsensitive bool                                    `json:"caseInsensitive,omitempty"`
}

type GoldenEvalRequest struct {
	TenantID        string           `json:"-"`
	ProjectID       string           `json:"-"`
	AssetID         string           `json:"-"`
	VersionNumber   int64            `json:"-"`
	IdempotencyKey  string           `json:"-"`
	DatasetURI      string           `json:"datasetURI,omitempty"`
	Cases           []GoldenEvalCase `json:"cases,omitempty" binding:"max=100"`
	Model           string           `json:"model,omitempty"`
	Temperature     *float64         `json:"temperature,omitempty" binding:"omitempty,gte=0,lte=2"`
	MaxTokens       *int             `json:"maxTokens,omitempty" binding:"omitempty,min=1"`
	PassThreshold   *float64         `json:"passThreshold,omitempty" binding:"omitempty,gte=0,lte=1"` // Defaults to 1.
	BaselineVersion *int64           `json:"baselineVersion,omitempty" binding:"omitempty,min=1"`
}

type EvalCaseResult struct {
	ID             string `json:"id"`
	Grader         string `json:"grader"`
	Passed         bool   `json:"passed"`
	Output         string `json:"output,omitempty"`
	Error          string `json:"error,omitempty"`
	BaselinePassed *bool  `json:"baselinePassed,omitempty"`
	BaselineError  string `json:"baselineError,omitempty"`
}

type EvalSummary struct {
	Error            string           `json:"error,omitempty"`
	LLMCalls         int              `json:"llmCalls"`     // Includes target and baseline requests.
	LLMSuccesses     int              `json:"llmSuccesses"` // Successful responses, regardless of grade.
	Model            string           `json:"model"`
	PassThreshold    float64          `json:"passThreshold"`
	PassedCount      int              `json:"passedCount"`
	FailedCount      int              `json:"failedCount"`
	ErrorCount       int              `json:"errorCount"`
	PassRate         float64          `json:"passRate"`
	BaselinePassRate *float64         `json:"baselinePassRate,omitempty"`
	PassRateDelta    *float64         `json:"passRateDelta,omitempty"`
	Results          []EvalCaseResult `json:"results,omitempty"`
}

type EvalRunResponse struct {
	ID                 string      `json:"id"`
	AssetID            string      `json:"assetID"`
	VersionNumber      int64       `json:"versionNumber"`
	VersionURI         string      `json:"versionURI"`
	BaselineVersionURI *string     `json:"baselineVersionURI,omitempty"`
	DatasetURI         *string     `json:"datasetURI,omitempty"`
	Source             string      `json:"source"`
	Status             string      `json:"status"`
	Summary            EvalSummary `json:"summary"`
	CreatedBy          string      `json:"createdBy"`
	CreatedAt          time.Time   `json:"createdAt"`
	FinishedAt         *time.Time  `json:"finishedAt,omitempty"`
}

type ListVersionEvalsRequest struct {
	VersionPath
	PageQuery
	TenantID  string `json:"-" form:"-" uri:"-"`
	ProjectID string `json:"-" form:"-" uri:"-"`
}

type GetEvalRunRequest struct {
	AssetPath
	EvalID    string `json:"-" uri:"evalID" form:"-" binding:"required"`
	TenantID  string `json:"-" form:"-" uri:"-"`
	ProjectID string `json:"-" form:"-" uri:"-"`
}

type ListVersionEvalsResponse struct {
	Items      []EvalRunResponse `json:"items"`
	NextCursor string            `json:"nextCursor,omitempty"`
}
