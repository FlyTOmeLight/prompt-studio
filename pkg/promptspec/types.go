// Package promptspec implements the versioned Prompt Studio payload contracts.
package promptspec

import (
	"encoding/json/v2"
	"fmt"
)

type PromptType string

const (
	TypeText PromptType = "text"
	TypeChat PromptType = "chat"

	PromptSchemaVersion  = "prompt/v1"
	SnippetSchemaVersion = "prompt-snippet/v1"
	TemplateSyntax       = "mustache-strict/v1"
	MaxCompiledBytes     = 128 << 10
	maxPayloadBytes      = 256 << 10
)

const (
	RoleSystem      = "system"
	RoleUser        = "user"
	RoleAssistant   = "assistant"
	RolePlaceholder = "placeholder"
)

type ChatMessageTemplate struct {
	Role     string `json:"role"`
	Template string `json:"template,omitempty"`
	Name     string `json:"name,omitempty"`
	Required bool   `json:"required,omitzero"`
}

func (m ChatMessageTemplate) MarshalJSON() ([]byte, error) {
	type message ChatMessageTemplate
	if m.Role == RolePlaceholder {
		return json.Marshal(struct {
			message
			Required bool `json:"required"`
		}{message: message(m), Required: m.Required})
	}
	return json.Marshal(message(m))
}

func (m *ChatMessageTemplate) UnmarshalJSON(data []byte) error {
	type message ChatMessageTemplate
	var wire struct {
		message
		Required *bool `json:"required"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Role == RolePlaceholder && wire.Required == nil {
		return specError(InvalidParameter, "required", "a placeholder must declare whether it is required")
	}
	*m = ChatMessageTemplate(wire.message)
	if wire.Required != nil {
		m.Required = *wire.Required
	}
	return nil
}

type RenderedMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type PromptBody struct {
	Template string                `json:"template,omitempty"`
	Messages []ChatMessageTemplate `json:"messages,omitempty"`
}

type SnippetRef struct {
	ArtifactURI   string `json:"artifactURI"`
	ContentDigest string `json:"contentDigest"`
}

type PromptSourcePayload struct {
	SchemaVersion    string                `json:"schemaVersion"`
	PromptType       PromptType            `json:"promptType"`
	TemplateSyntax   string                `json:"templateSyntax"`
	Snippets         map[string]SnippetRef `json:"snippets,omitempty"`
	Body             PromptBody            `json:"body"`
	VariablesSchema  map[string]any        `json:"variablesSchema"`
	OutputSchema     map[string]any        `json:"outputSchema,omitempty"`
	RecommendedModel map[string]any        `json:"recommendedModel,omitempty"`
}

type PromptVersionPayload struct {
	PromptSourcePayload
	CompiledTemplate string                `json:"compiledTemplate,omitzero"`
	CompiledMessages []ChatMessageTemplate `json:"compiledMessages,omitempty"`
	CommitMessage    string                `json:"commitMessage"`
	ContentDigest    string                `json:"contentDigest"`
}

type SnippetSourcePayload struct {
	SchemaVersion string `json:"schemaVersion"`
	Category      string `json:"category"`
	Content       string `json:"content"`
}

type SnippetVersionPayload struct {
	SnippetSourcePayload
	CommitMessage string `json:"commitMessage"`
	ContentDigest string `json:"contentDigest"`
}

// RenderManifest is the portion of the execution manifest derived by rendering.
// The caller supplies the resolved prompt URI, ID and version.
type RenderManifest struct {
	VariablesDigest string   `json:"variablesDigest"`
	SnippetURIs     []string `json:"snippetURIs"`
}

type ErrorCode string

const (
	InvalidParameter        ErrorCode = "InvalidParameter"
	InvalidPromptSyntax     ErrorCode = "InvalidPromptSyntax"
	InvalidVariablesSchema  ErrorCode = "InvalidVariablesSchema"
	InvalidPromptVariables  ErrorCode = "InvalidPromptVariables"
	SnippetReferenceInvalid ErrorCode = "SnippetReferenceInvalid"
	SecretDetected          ErrorCode = "SecretDetected"
	PayloadTooLarge         ErrorCode = "PayloadTooLarge"
)

// Error carries a stable code and identifies the field that failed validation.
type Error struct {
	Code    ErrorCode `json:"code"`
	Path    string    `json:"path,omitempty"`
	Message string    `json:"message"`
}

func (e *Error) Error() string {
	if e.Path == "" {
		return string(e.Code) + ": " + e.Message
	}
	return fmt.Sprintf("%s: %s: %s", e.Code, e.Path, e.Message)
}

func specError(code ErrorCode, path, message string) *Error {
	return &Error{Code: code, Path: path, Message: message}
}
