package promptspec

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const snippetURI = "artifact://tenant/projects/project/artifacts/prompt-snippet/art/versions/ver"

var scope = CompileOptions{TenantID: "tenant", ProjectID: "project"}

func wantCode(t *testing.T, err error, code ErrorCode) {
	t.Helper()
	var spec *Error
	if !errors.As(err, &spec) || spec.Code != code {
		t.Fatalf("got %v; want error code %s", err, code)
	}
}

func fields(properties map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
}

func noFields() map[string]any {
	return fields(map[string]any{})
}

func property(kind string) map[string]any {
	return map[string]any{"type": kind}
}

func textSource(text string, schema map[string]any) PromptSourcePayload {
	return PromptSourcePayload{
		SchemaVersion: PromptSchemaVersion, TemplateSyntax: TemplateSyntax, PromptType: TypeText,
		Body: PromptBody{Template: text}, VariablesSchema: schema,
	}
}

func chatSource(messages []ChatMessageTemplate, schema map[string]any) PromptSourcePayload {
	return PromptSourcePayload{
		SchemaVersion: PromptSchemaVersion, TemplateSyntax: TemplateSyntax, PromptType: TypeChat,
		Body: PromptBody{Messages: messages}, VariablesSchema: schema,
	}
}

func makeSnippet(t *testing.T, content string) SnippetVersionPayload {
	t.Helper()
	version, err := CompileSnippet(
		SnippetSourcePayload{SchemaVersion: SnippetSchemaVersion, Category: "guardrail", Content: content},
		"",
	)
	if err != nil {
		t.Fatal(err)
	}
	return version
}

func TestMustacheTextRendering(t *testing.T) {
	tests := []struct {
		name, source, want string
		schema, values     map[string]any
		code               ErrorCode
	}{
		{
			name:   "backslashes",
			source: `\\d C:\Users\alice \"example\" \n`,
			want:   `\\d C:\Users\alice \"example\" \n`,
		},
		{name: "escapes", source: `\{{literal}} \\{{x}} }} \}} \{{{`, want: `{{literal}} \{{x}} }} \}} {{{`},
		{name: "empty", code: InvalidParameter},
		{name: "whitespace_only", source: " \t\n\u2003", code: InvalidParameter},
		{
			name:   "spaced_variable",
			source: "{{ \tname\r\n }}{{name}}",
			want:   "{{other}}{{other}}",
			schema: fields(
				map[string]any{"name": property("string")},
			),
			values: map[string]any{"name": "{{other}}"},
		},
		{name: "triple_brace", source: "{{{x}}}", code: InvalidPromptSyntax},
		{name: "unclosed", source: "{{x}", code: InvalidPromptSyntax},
		{name: "invalid_identifier", source: "{{foo.bar}}", code: InvalidPromptSyntax},
		{name: "spaced_partial_marker", source: "{{ > foo}}", code: InvalidPromptSyntax},
		{name: "comment", source: "{{! foo}}", code: InvalidPromptSyntax},
		{name: "section", source: "{{#foo}}", code: InvalidPromptSyntax},
		{name: "empty_expression", source: "{{ }}", code: InvalidPromptSyntax},
		{name: "name_too_long", source: "{{" + strings.Repeat("a", 65) + "}}", code: InvalidPromptSyntax},
		{name: "missing_declaration", source: "{{name}}", code: InvalidVariablesSchema},
		{
			name:   "unused_declaration",
			source: "plain",
			schema: fields(map[string]any{"name": property("string")}),
			code:   InvalidVariablesSchema,
		},
		{
			name:   "missing_value",
			source: "{{name}}",
			schema: fields(map[string]any{"name": property("string")}),
			code:   InvalidPromptVariables,
		},
		{
			name:   "null_value",
			source: "{{name}}",
			schema: fields(map[string]any{"name": property("string")}),
			values: map[string]any{"name": nil},
			code:   InvalidPromptVariables,
		},
		{name: "missing_snippet", source: "{{> absent}}", code: SnippetReferenceInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			schema := tt.schema
			if schema == nil {
				schema = noFields()
			}
			p, err := CompilePrompt(textSource(tt.source, schema), nil, scope)
			if err == nil {
				var rendered string
				rendered, _, err = RenderText(p, nil, tt.values)
				if err == nil && rendered != tt.want {
					t.Errorf("got rendered %q; want %q", rendered, tt.want)
				}
			}
			if tt.code != "" {
				wantCode(t, err, tt.code)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnippetExpansion(t *testing.T) {
	snippet := makeSnippet(t, `docs \{{example}}`)
	template := textSource("{{> section}}\n{{name}}", fields(map[string]any{"name": property("string")}))
	template.Snippets = map[string]SnippetRef{
		"section": {ArtifactURI: snippetURI, ContentDigest: snippet.ContentDigest},
	}
	resolved := map[string]SnippetVersionPayload{"section": snippet}
	version, err := CompilePrompt(template, resolved, scope)
	if err != nil || version.CompiledTemplate != "docs \\{{example}}\n{{name}}" {
		t.Fatalf("expanded template %q, error %v", version.CompiledTemplate, err)
	}
	text, manifest, err := RenderText(version, nil, map[string]any{"name": "Ada"})
	if err != nil || text != "docs {{example}}\nAda" ||
		!reflect.DeepEqual(manifest.SnippetURIs, []string{snippetURI}) {
		t.Fatalf("render = %q, %#v, %v", text, manifest, err)
	}

	for _, tt := range []struct {
		name    string
		source  string
		snippet string
		code    ErrorCode
	}{
		{name: "whitespace_expansion", source: "{{> section}}", snippet: " \t", code: InvalidParameter},
		{name: "unused", source: "plain", snippet: "static", code: SnippetReferenceInvalid},
		{name: "accidental_expression", source: "{{> section}}{v}}", snippet: "{", code: InvalidPromptSyntax},
		{name: "accidental_escape", source: "{{> section}}{{v}}", snippet: "\\", code: InvalidPromptSyntax},
		{name: "secret_across_boundary", source: "ftk_{{> section}}", snippet: strings.Repeat("a", 16), code: SecretDetected},
	} {
		t.Run(tt.name, func(t *testing.T) {
			snippet := makeSnippet(t, tt.snippet)
			schema := noFields()
			if tt.name == "accidental_escape" {
				schema = fields(map[string]any{"v": property("string")})
			}
			draft := textSource(tt.source, schema)
			draft.Snippets = map[string]SnippetRef{
				"section": {ArtifactURI: snippetURI, ContentDigest: snippet.ContentDigest},
			}
			_, err := CompilePrompt(draft, map[string]SnippetVersionPayload{"section": snippet}, scope)
			wantCode(t, err, tt.code)
		})
	}
	tampered := snippet
	tampered.Content = "different"
	_, err = CompilePrompt(template, map[string]SnippetVersionPayload{"section": tampered}, scope)
	wantCode(t, err, SnippetReferenceInvalid)
	_, err = CompilePrompt(template, resolved, CompileOptions{TenantID: "tenant", ProjectID: "different"})
	wantCode(t, err, SnippetReferenceInvalid)
	_, err = CompilePrompt(template, nil, scope)
	wantCode(t, err, SnippetReferenceInvalid)
	for _, invalid := range []string{"{{x}}", "{{> s}}", "{{{x}}}", "{{x"} {
		_, err := CompileSnippet(
			SnippetSourcePayload{SchemaVersion: SnippetSchemaVersion, Category: "static", Content: invalid},
			"",
		)
		wantCode(t, err, InvalidPromptSyntax)
	}
}

func TestChatRenderingAndWirePayload(t *testing.T) {
	draft := chatSource([]ChatMessageTemplate{
		{Role: RoleSystem, Template: "Hi {{name}}"},
		{Role: RolePlaceholder, Name: "optional"},
		{Role: RolePlaceholder, Name: "history", Required: true},
		{Role: RoleUser, Template: "{{question}}"},
	}, fields(map[string]any{"name": property("string"), "question": property("string")}))
	draft.OutputSchema = map[string]any{"type": "object"}
	p, err := CompilePrompt(draft, nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(p)
	if err != nil || !strings.Contains(string(wire), `{"role":"placeholder","name":"optional","required":false}`) {
		t.Fatalf("unexpected wire payload: %s, %v", wire, err)
	}
	var roundTrip PromptVersionPayload
	if err := json.Unmarshal(wire, &roundTrip); err != nil || !reflect.DeepEqual(p, roundTrip) {
		t.Fatalf("payload did not round-trip: %#v, %v", roundTrip, err)
	}
	var missing ChatMessageTemplate
	wantCode(t, json.Unmarshal([]byte(`{"role":"placeholder","name":"past"}`), &missing), InvalidParameter)
	defaults := map[string]any{"name": "Ada"}
	values := map[string]any{"question": "any questions?"}
	history := []RenderedMessage{{Role: RoleAssistant, Content: "{{unchanged}}"}}
	got, manifest, err := RenderChat(p, defaults, values, map[string][]RenderedMessage{"history": history})
	want := []RenderedMessage{
		{Role: RoleSystem, Content: "Hi Ada"},
		history[0],
		{Role: RoleUser, Content: "any questions?"},
	}
	if err != nil || !reflect.DeepEqual(got, want) || !validDigest(manifest.VariablesDigest) {
		t.Fatalf("messages = %#v, manifest = %#v, error %v", got, manifest, err)
	}
	_, _, err = RenderChat(p, defaults, values, nil)
	wantCode(t, err, InvalidPromptVariables)
	got, _, err = RenderChat(p, defaults, values, map[string][]RenderedMessage{"history": {}})
	if err != nil || len(got) != 2 {
		t.Fatalf("explicit empty history should be valid: %#v, %v", got, err)
	}
	_, _, err = RenderChat(p, defaults, values, map[string][]RenderedMessage{"history": {{Role: RolePlaceholder}}})
	wantCode(t, err, InvalidPromptVariables)
	_, _, err = RenderText(p, nil, nil)
	wantCode(t, err, InvalidParameter)
}

func TestPublicationGuards(t *testing.T) {
	for _, tt := range []struct {
		name   string
		prompt PromptSourcePayload
		code   ErrorCode
	}{
		{name: "type", prompt: PromptSourcePayload{SchemaVersion: PromptSchemaVersion, TemplateSyntax: TemplateSyntax, PromptType: "wrong"}, code: InvalidParameter},
		{name: "schema_version", prompt: PromptSourcePayload{SchemaVersion: "wrong"}, code: InvalidParameter},
		{name: "syntax_version", prompt: PromptSourcePayload{SchemaVersion: PromptSchemaVersion, TemplateSyntax: "wrong"}, code: InvalidParameter},
		{name: "role", prompt: chatSource([]ChatMessageTemplate{{Role: "tool"}}, noFields()), code: InvalidParameter},
		{name: "duplicate_slot", prompt: chatSource([]ChatMessageTemplate{{Role: RolePlaceholder, Name: "x"}, {Role: RolePlaceholder, Name: "x"}}, noFields()), code: InvalidParameter},
		{name: "slot_with_template", prompt: chatSource([]ChatMessageTemplate{{Role: RolePlaceholder, Name: "x", Template: "invalid"}}, noFields()), code: InvalidParameter},
		{name: "chat_has_text", prompt: PromptSourcePayload{SchemaVersion: PromptSchemaVersion, TemplateSyntax: TemplateSyntax, PromptType: TypeChat, Body: PromptBody{Template: "invalid"}}, code: InvalidParameter},
		{name: "expanded_text_limit", prompt: textSource(strings.Repeat("界", MaxCompiledBytes/3+1), noFields()), code: PayloadTooLarge},
		{name: "expanded_chat_total", prompt: chatSource([]ChatMessageTemplate{{Role: RoleSystem, Template: strings.Repeat("x", MaxCompiledBytes)}, {Role: RoleUser, Template: "x"}}, noFields()), code: PayloadTooLarge},
		{name: "serialization_limit", prompt: textSource("x"+strings.Repeat("\n", MaxCompiledBytes/2+1), noFields()), code: PayloadTooLarge},
		{name: "secret", prompt: textSource("do not share sk-"+strings.Repeat("a", 20), noFields()), code: SecretDetected},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CompilePrompt(tt.prompt, nil, scope)
			wantCode(t, err, tt.code)
		})
	}
	text := textSource("hi", noFields())
	text.OutputSchema = map[string]any{"type": "object"}
	_, err := CompilePrompt(text, nil, scope)
	wantCode(t, err, InvalidParameter)
	text.OutputSchema = map[string]any{}
	if _, err := CompilePrompt(text, nil, scope); err != nil {
		t.Fatal(err)
	}
	snippet := makeSnippet(t, strings.Repeat("x", MaxCompiledBytes))
	limit := textSource("{{> all}}", noFields())
	limit.Snippets = map[string]SnippetRef{"all": {ArtifactURI: snippetURI, ContentDigest: snippet.ContentDigest}}
	p, err := CompilePrompt(limit, map[string]SnippetVersionPayload{"all": snippet}, scope)
	if err != nil || len(p.CompiledTemplate) != MaxCompiledBytes {
		t.Fatalf("could not compile exactly 128 KiB: %d, %v", len(p.CompiledTemplate), err)
	}
	limit.Body.Template += "x"
	_, err = CompilePrompt(limit, map[string]SnippetVersionPayload{"all": snippet}, scope)
	wantCode(t, err, PayloadTooLarge)
}

func TestSecretScanning(t *testing.T) {
	for _, secret := range []string{
		"-----BEGIN RSA PRIVATE KEY-----",
		"-----BEGIN PRIVATE KEY-----",
		"ftk_" + strings.Repeat("a", 16),
		"sk-ant-" + strings.Repeat("B", 25),
		"AKIA" + strings.Repeat("0", 16),
		"ghp_" + strings.Repeat("a", 36),
		"Bearer gho_" + strings.Repeat("0", 36),
		"Authorization: Bearer " + strings.Repeat("x", 32),
		"Bearer eyJ" + strings.Repeat("a", 10) + "." + strings.Repeat("b", 12) + "." + strings.Repeat("c", 25),
	} {
		err := ScanSecrets(secret)
		wantCode(t, err, SecretDetected)
		if strings.Contains(err.Error(), secret) {
			t.Fatal("error exposed the matched credential")
		}
	}
	if err := ScanSecrets("手机号 13800138000，文档示例 'Authorization: Bearer <token>' 或 sk-example"); err != nil {
		t.Fatal(err)
	}
	draft := textSource("{{x}}", fields(map[string]any{
		"x": map[string]any{"type": "string", "default": "ftk_" + strings.Repeat("a", 16)},
	}))
	_, err := CompilePrompt(draft, nil, scope)
	wantCode(t, err, SecretDetected)
	_, err = CompileSnippet(
		SnippetSourcePayload{
			SchemaVersion: SnippetSchemaVersion,
			Category:      "guardrail",
			Content:       "AKIA" + strings.Repeat("Z", 16),
		},
		"",
	)
	wantCode(t, err, SecretDetected)
}
