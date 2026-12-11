package promptspec

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// CompileOptions carries the publication scope and commit message. The caller
// resolves the snippet references and checks the remote version's ready status
// and the artifact's archive status before compiling.
type CompileOptions struct {
	// TenantID is the tenant that owns the prompt and its referenced snippets.
	TenantID string

	// ProjectID is the prompt's project and the allowed project for scoped snippets.
	ProjectID string

	// AllowTenantShared permits tenant-scoped snippets in the same tenant.
	AllowTenantShared bool

	// CommitMessage is stored in the compiled prompt version.
	CommitMessage string
}

// CompileSnippet validates a snippet and creates its publishable payload with a
// content digest. Failures return InvalidParameter, InvalidPromptSyntax,
// PayloadTooLarge, or SecretDetected.
func CompileSnippet(source SnippetSourcePayload, commitMessage string) (SnippetVersionPayload, error) {
	if source.SchemaVersion != SnippetSchemaVersion {
		return SnippetVersionPayload{}, specError(
			InvalidParameter,
			"schemaVersion",
			"expected prompt-snippet/v1",
		)
	}
	if source.Category == "" || !utf8.ValidString(source.Category) {
		return SnippetVersionPayload{}, specError(
			InvalidParameter,
			"category",
			"expected a nonempty UTF-8 category",
		)
	}
	if len(source.Content) > MaxCompiledBytes {
		return SnippetVersionPayload{}, specError(PayloadTooLarge, "content", "snippet exceeds 128 KiB")
	}
	if _, err := scanSnippet(source.Content); err != nil {
		return SnippetVersionPayload{}, err
	}
	version := SnippetVersionPayload{SnippetSourcePayload: source, CommitMessage: commitMessage}
	digest, err := SnippetContentDigest(version)
	if err != nil {
		return SnippetVersionPayload{}, specError(
			InvalidParameter,
			"contentDigest",
			"snippet cannot be encoded as canonical JSON",
		)
	}
	version.ContentDigest = digest
	if err := validatePublication(version); err != nil {
		return SnippetVersionPayload{}, err
	}
	return version, nil
}

// CompilePrompt expands resolved immutable snippet versions keyed by the local
// aliases in source.Snippets and creates the publishable payload. Invalid input
// returns InvalidParameter, InvalidVariablesSchema, InvalidPromptSyntax, or
// SnippetReferenceInvalid. Size and credential checks return PayloadTooLarge
// or SecretDetected.
func CompilePrompt(
	source PromptSourcePayload,
	snippets map[string]SnippetVersionPayload,
	opts CompileOptions,
) (PromptVersionPayload, error) {
	if source.SchemaVersion != PromptSchemaVersion {
		return PromptVersionPayload{}, specError(InvalidParameter, "schemaVersion", "expected prompt/v1")
	}
	if source.TemplateSyntax != TemplateSyntax {
		return PromptVersionPayload{}, specError(
			InvalidParameter,
			"templateSyntax",
			"expected mustache-strict/v1",
		)
	}
	if err := validatePromptShape(
		source.PromptType,
		source.Body.Template,
		"body.template",
		source.Body.Messages,
		source.OutputSchema,
	); err != nil {
		return PromptVersionPayload{}, err
	}
	schema, err := parseVariablesSchema(source.VariablesSchema)
	if err != nil {
		return PromptVersionPayload{}, err
	}
	literals, err := resolveLiterals(source.Snippets, snippets, opts)
	if err != nil {
		return PromptVersionPayload{}, err
	}

	compiler := templateCompiler{
		schema: schema, snippets: literals,
		usedVariables: make(map[string]bool), usedSnippets: make(map[string]bool),
		remainingBytes: MaxCompiledBytes,
	}
	version := PromptVersionPayload{PromptSourcePayload: source, CommitMessage: opts.CommitMessage}
	switch source.PromptType {
	case TypeText:
		version.CompiledTemplate, err = compiler.expand(source.Body.Template, "body.template")
		if err != nil {
			return PromptVersionPayload{}, err
		}
		if strings.TrimSpace(version.CompiledTemplate) == "" {
			return PromptVersionPayload{}, specError(
				InvalidParameter,
				"compiledTemplate",
				"text prompts require a nonempty compiled template",
			)
		}
		if err := scanSecrets(version.CompiledTemplate, "compiledTemplate"); err != nil {
			return PromptVersionPayload{}, err
		}
	case TypeChat:
		version.CompiledMessages = slices.Clone(source.Body.Messages)
		for i, message := range version.CompiledMessages {
			if message.Role == RolePlaceholder {
				continue
			}
			path := fmt.Sprintf("body.messages[%d].template", i)
			compiled, err := compiler.expand(message.Template, path)
			if err != nil {
				return PromptVersionPayload{}, err
			}
			if err := scanSecrets(compiled, path); err != nil {
				return PromptVersionPayload{}, err
			}
			version.CompiledMessages[i].Template = compiled
		}
	}
	if len(compiler.usedSnippets) != len(source.Snippets) {
		return PromptVersionPayload{}, specError(
			SnippetReferenceInvalid,
			"snippets",
			"declared snippet is not referenced by the template",
		)
	}
	if len(compiler.usedVariables) != len(schema.properties) {
		for _, name := range slices.Sorted(maps.Keys(schema.properties)) {
			if !compiler.usedVariables[name] {
				return PromptVersionPayload{}, specError(
					InvalidVariablesSchema,
					"variablesSchema.properties."+name,
					"declared variable is not referenced by the template",
				)
			}
		}
	}
	version.ContentDigest, err = PromptContentDigest(version)
	if err != nil {
		return PromptVersionPayload{}, specError(
			InvalidParameter,
			"contentDigest",
			"prompt cannot be encoded as canonical JSON",
		)
	}
	if err := validatePublication(version); err != nil {
		return PromptVersionPayload{}, err
	}
	return version, nil
}

func resolveLiterals(
	refs map[string]SnippetRef,
	versions map[string]SnippetVersionPayload,
	opts CompileOptions,
) (map[string]literalSnippet, error) {
	if len(refs) != len(versions) {
		return nil, specError(
			SnippetReferenceInvalid,
			"snippets",
			"resolved snippets must match the reference table",
		)
	}
	out := make(map[string]literalSnippet, len(refs))
	for _, name := range slices.Sorted(maps.Keys(refs)) {
		ref := refs[name]
		if !validIdentifier(name) {
			return nil, specError(SnippetReferenceInvalid, "snippets", "invalid snippet alias")
		}
		if err := ValidateSnippetRefURI(
			ref.ArtifactURI,
			opts.TenantID,
			opts.ProjectID,
			opts.AllowTenantShared,
		); err != nil {
			return nil, err
		}
		path := "snippets." + name
		version, ok := versions[name]
		if !ok || version.SchemaVersion != SnippetSchemaVersion || !validDigest(ref.ContentDigest) ||
			ref.ContentDigest != version.ContentDigest {
			return nil, specError(
				SnippetReferenceInvalid,
				path,
				"invalid resolved snippet or digest mismatch",
			)
		}
		if len(version.Content) > MaxCompiledBytes {
			return nil, specError(PayloadTooLarge, path, "snippet exceeds 128 KiB")
		}
		digest, err := SnippetContentDigest(version)
		if err != nil || digest != ref.ContentDigest {
			return nil, specError(
				SnippetReferenceInvalid,
				path,
				"resolved snippet content does not match its digest",
			)
		}
		tokens, err := scanSnippet(version.Content)
		if err != nil {
			return nil, err
		}
		out[name] = literalSnippet{content: version.Content, tokens: tokens}
	}
	return out, nil
}

func validatePromptShape(
	kind PromptType,
	text, textPath string,
	messages []ChatMessageTemplate,
	output map[string]any,
) error {
	switch kind {
	case TypeText:
		if strings.TrimSpace(text) == "" {
			return specError(InvalidParameter, textPath, "text prompts require a nonempty template")
		}
		if len(output) != 0 {
			return specError(
				InvalidParameter,
				"outputSchema",
				"outputSchema is only supported for chat prompts",
			)
		}
		if len(messages) != 0 {
			return specError(InvalidParameter, "messages", "text prompts cannot contain messages")
		}
	case TypeChat:
		if text != "" || len(messages) == 0 {
			return specError(InvalidParameter, "messages", "chat prompts require a message list")
		}
		names := make(map[string]bool)
		for i, m := range messages {
			path := fmt.Sprintf("messages[%d]", i)
			switch m.Role {
			case RolePlaceholder:
				if !validIdentifier(m.Name) || m.Template != "" || names[m.Name] {
					return specError(
						InvalidParameter,
						path,
						"placeholder requires a unique name and no template",
					)
				}
				names[m.Name] = true
			case RoleSystem, RoleUser, RoleAssistant:
				if m.Name != "" || m.Required {
					return specError(
						InvalidParameter,
						path,
						"name and required are only supported for placeholders",
					)
				}
			default:
				return specError(InvalidParameter, path+".role", "unsupported chat role")
			}
		}
	default:
		return specError(InvalidParameter, "promptType", "expected text or chat")
	}
	return nil
}

func validatePublication(payload any) error {
	// The wire size uses the artifact payload's compact JSON representation.
	wire, err := json.Marshal(payload)
	if err != nil {
		return specError(InvalidParameter, "", "invalid JSON payload")
	}
	if len(wire) > maxPayloadBytes {
		return specError(PayloadTooLarge, "", "version payload exceeds 256 KiB")
	}
	// Canonical strings expose credentials represented by escaped Unicode in
	// arbitrary JSON metadata, such as defaults, schema fields or annotations.
	canonical, err := CanonicalJSON(payload)
	if err != nil {
		return specError(InvalidParameter, "", "invalid canonical JSON payload")
	}
	return scanSecrets(string(canonical), "")
}

// RenderText renders a compiled text prompt with values merged by MergeVariables.
// It returns a render manifest, or InvalidParameter, InvalidVariablesSchema,
// InvalidPromptVariables, or InvalidPromptSyntax on failure.
func RenderText(payload PromptVersionPayload, defaults, variables map[string]any) (string, RenderManifest, error) {
	if payload.PromptType != TypeText {
		return "", RenderManifest{}, specError(
			InvalidParameter,
			"promptType",
			"RenderText requires a text prompt",
		)
	}
	values, err := prepareRender(payload, defaults, variables)
	if err != nil {
		return "", RenderManifest{}, err
	}
	text, err := renderTemplate(payload.CompiledTemplate, "compiledTemplate", values)
	if err != nil {
		return "", RenderManifest{}, err
	}
	manifest, err := renderManifest(payload.Snippets, values)
	if err != nil {
		return "", RenderManifest{}, err
	}
	return text, manifest, nil
}

// RenderChat renders a compiled chat prompt and inserts messages keyed by
// placeholder name. Required placeholders need a non-nil message slice.
// It returns a render manifest, or InvalidParameter, InvalidVariablesSchema,
// InvalidPromptVariables, or InvalidPromptSyntax on failure.
func RenderChat(
	payload PromptVersionPayload,
	defaults, variables map[string]any,
	placeholders map[string][]RenderedMessage,
) ([]RenderedMessage, RenderManifest, error) {
	if payload.PromptType != TypeChat {
		return nil, RenderManifest{}, specError(
			InvalidParameter,
			"promptType",
			"RenderChat requires a chat prompt",
		)
	}
	values, err := prepareRender(payload, defaults, variables)
	if err != nil {
		return nil, RenderManifest{}, err
	}
	rendered := make([]RenderedMessage, 0, len(payload.CompiledMessages))
	for i, message := range payload.CompiledMessages {
		if message.Role == RolePlaceholder {
			history := placeholders[message.Name]
			if message.Required && history == nil {
				return nil, RenderManifest{}, specError(
					InvalidPromptVariables,
					"placeholders."+message.Name,
					"required placeholder is missing",
				)
			}
			for _, entry := range history {
				switch entry.Role {
				case RoleSystem, RoleUser, RoleAssistant:
				default:
					return nil, RenderManifest{}, specError(
						InvalidPromptVariables,
						"placeholders."+message.Name,
						"invalid message role",
					)
				}
			}
			rendered = append(rendered, history...)
			continue
		}
		path := fmt.Sprintf("compiledMessages[%d].template", i)
		text, err := renderTemplate(message.Template, path, values)
		if err != nil {
			return nil, RenderManifest{}, err
		}
		rendered = append(rendered, RenderedMessage{Role: message.Role, Content: text})
	}
	manifest, err := renderManifest(payload.Snippets, values)
	if err != nil {
		return nil, RenderManifest{}, err
	}
	return rendered, manifest, nil
}

func prepareRender(payload PromptVersionPayload, defaults, variables map[string]any) (map[string]any, error) {
	if payload.SchemaVersion != PromptSchemaVersion || payload.TemplateSyntax != TemplateSyntax {
		return nil, specError(
			InvalidParameter,
			"schemaVersion",
			"unsupported schema version or template syntax",
		)
	}
	if err := validatePromptShape(
		payload.PromptType,
		payload.CompiledTemplate,
		"compiledTemplate",
		payload.CompiledMessages,
		payload.OutputSchema,
	); err != nil {
		return nil, err
	}
	return MergeVariables(payload.VariablesSchema, defaults, variables)
}

func renderManifest(snippets map[string]SnippetRef, values map[string]any) (RenderManifest, error) {
	digest, err := VariablesDigest(values)
	if err != nil {
		return RenderManifest{}, specError(
			InvalidPromptVariables,
			"variables",
			"variables cannot be encoded as canonical JSON",
		)
	}
	manifest := RenderManifest{
		VariablesDigest: digest,
		SnippetURIs:     make([]string, 0, len(snippets)),
	}
	for _, alias := range slices.Sorted(maps.Keys(snippets)) {
		manifest.SnippetURIs = append(manifest.SnippetURIs, snippets[alias].ArtifactURI)
	}
	return manifest, nil
}
