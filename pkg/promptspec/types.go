// Package promptspec implements the versioned Prompt Studio payload contracts.
package promptspec

import (
	"encoding/json/v2"
	"fmt"
)

// PromptType identifies the shape of a prompt body.
type PromptType string

const (
	// TypeText selects a single text template.
	TypeText PromptType = "text"

	// TypeChat selects an ordered list of chat message templates.
	TypeChat PromptType = "chat"

	// PromptSchemaVersion identifies the supported prompt payload schema.
	PromptSchemaVersion = "prompt/v1"

	// SnippetSchemaVersion identifies the supported snippet payload schema.
	SnippetSchemaVersion = "prompt-snippet/v1"

	// TemplateSyntax identifies the strict Mustache subset used by prompt templates.
	TemplateSyntax = "mustache-strict/v1"

	// MaxCompiledBytes limits a compiled body or snippet content to 128 KiB.
	MaxCompiledBytes = 128 << 10
	maxPayloadBytes  = 256 << 10
)

const (
	// RoleSystem identifies a system instruction.
	RoleSystem = "system"

	// RoleUser identifies a user message.
	RoleUser = "user"

	// RoleAssistant identifies an assistant message.
	RoleAssistant = "assistant"

	// RolePlaceholder identifies a slot for caller-supplied messages.
	RolePlaceholder = "placeholder"
)

// ChatMessageTemplate is a message template or a named slot for history.
type ChatMessageTemplate struct {
	// Role is a message role or RolePlaceholder.
	Role string `json:"role"`

	// Template is the message text in TemplateSyntax.
	Template string `json:"template,omitempty"`

	// Name identifies a placeholder and must be unique within the prompt.
	Name string `json:"name,omitempty"`

	// Required specifies whether the caller must supply placeholder messages.
	Required bool `json:"required,omitzero"`
}

// MarshalJSON encodes the template and always includes required for a placeholder.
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

// UnmarshalJSON decodes a message template. A placeholder without an explicit
// boolean required field returns InvalidParameter.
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

// RenderedMessage is a chat message with final content.
type RenderedMessage struct {
	// Role is RoleSystem, RoleUser, or RoleAssistant.
	Role string `json:"role"`

	// Content is the rendered or caller-supplied message text.
	Content string `json:"content"`
}

// PromptBody holds the text or chat source templates for a prompt.
type PromptBody struct {
	// Template is the nonblank source for a text prompt.
	Template string `json:"template,omitempty"`

	// Messages is the ordered source message list for a chat prompt.
	Messages []ChatMessageTemplate `json:"messages,omitempty"`
}

// SnippetRef pins a snippet dependency to an immutable version and digest.
type SnippetRef struct {
	// ArtifactURI locates the immutable prompt-snippet version.
	ArtifactURI string `json:"artifactURI"`

	// ContentDigest is the expected SnippetContentDigest of that version.
	ContentDigest string `json:"contentDigest"`
}

// PromptSourcePayload is the authoring payload consumed by CompilePrompt.
type PromptSourcePayload struct {
	// SchemaVersion must equal PromptSchemaVersion.
	SchemaVersion string `json:"schemaVersion"`

	// PromptType selects the text or chat body shape.
	PromptType PromptType `json:"promptType"`

	// TemplateSyntax must equal the package constant TemplateSyntax.
	TemplateSyntax string `json:"templateSyntax"`

	// Snippets maps local template aliases to pinned snippet versions.
	Snippets map[string]SnippetRef `json:"snippets,omitempty"`

	// Body contains the source templates before snippet expansion.
	Body PromptBody `json:"body"`

	// VariablesSchema declares template variables and their constraints and defaults.
	VariablesSchema map[string]any `json:"variablesSchema"`

	// OutputSchema optionally describes structured output for a chat prompt.
	OutputSchema map[string]any `json:"outputSchema,omitempty"`

	// RecommendedModel carries optional model recommendations in the published payload.
	RecommendedModel map[string]any `json:"recommendedModel,omitempty"`
}

// PromptVersionPayload is the compiled, publishable prompt payload.
type PromptVersionPayload struct {
	// PromptSourcePayload retains the authoring payload used to compile the version.
	PromptSourcePayload

	// CompiledTemplate is the expanded text template for a text prompt.
	CompiledTemplate string `json:"compiledTemplate,omitzero"`

	// CompiledMessages lists expanded chat templates and their placeholders in order.
	CompiledMessages []ChatMessageTemplate `json:"compiledMessages,omitempty"`

	// CommitMessage records the publication message.
	CommitMessage string `json:"commitMessage"`

	// ContentDigest is the PromptContentDigest of the compiled version.
	ContentDigest string `json:"contentDigest"`
}

// SnippetSourcePayload is the authoring payload consumed by CompileSnippet.
type SnippetSourcePayload struct {
	// SchemaVersion must equal SnippetSchemaVersion.
	SchemaVersion string `json:"schemaVersion"`

	// Category is a nonempty UTF-8 category.
	Category string `json:"category"`

	// Content is the snippet text. It can contain escapes for literal template markers.
	Content string `json:"content"`
}

// SnippetVersionPayload is the validated, publishable snippet payload.
type SnippetVersionPayload struct {
	// SnippetSourcePayload retains the source used to compile this version.
	SnippetSourcePayload

	// CommitMessage records the publication message.
	CommitMessage string `json:"commitMessage"`

	// ContentDigest is the SnippetContentDigest of the version.
	ContentDigest string `json:"contentDigest"`
}

// RenderManifest is the portion of the execution manifest derived by rendering.
// The caller supplies the resolved prompt URI, ID and version.
type RenderManifest struct {
	// VariablesDigest hashes the combined defaults and runtime variables.
	VariablesDigest string `json:"variablesDigest"`

	// SnippetURIs lists the pinned snippet URIs ordered by local alias.
	SnippetURIs []string `json:"snippetURIs"`
}

// ErrorCode identifies a class of Prompt Studio contract errors.
type ErrorCode string

const (
	// InvalidParameter reports an invalid argument or payload field.
	InvalidParameter ErrorCode = "InvalidParameter"

	// InvalidPromptSyntax reports template syntax outside the supported subset.
	InvalidPromptSyntax ErrorCode = "InvalidPromptSyntax"

	// InvalidVariablesSchema reports an unsupported variables schema or declaration.
	InvalidVariablesSchema ErrorCode = "InvalidVariablesSchema"

	// InvalidPromptVariables reports invalid or missing render inputs.
	InvalidPromptVariables ErrorCode = "InvalidPromptVariables"

	// SnippetReferenceInvalid reports a missing or invalid snippet dependency.
	SnippetReferenceInvalid ErrorCode = "SnippetReferenceInvalid"

	// SecretDetected reports a match for a supported credential pattern.
	SecretDetected ErrorCode = "SecretDetected"

	// PayloadTooLarge reports a compiled content or publication size limit violation.
	PayloadTooLarge ErrorCode = "PayloadTooLarge"
)

// Error carries a stable code and identifies the field that failed validation.
type Error struct {
	// Code classifies the error for callers.
	Code ErrorCode `json:"code"`

	// Path identifies the offending field when known.
	Path string `json:"path,omitempty"`

	// Message describes the failure.
	Message string `json:"message"`
}

// Error formats the code, optional field path, and message.
func (e *Error) Error() string {
	if e.Path == "" {
		return string(e.Code) + ": " + e.Message
	}
	return fmt.Sprintf("%s: %s: %s", e.Code, e.Path, e.Message)
}

func specError(code ErrorCode, path, message string) *Error {
	return &Error{Code: code, Path: path, Message: message}
}
