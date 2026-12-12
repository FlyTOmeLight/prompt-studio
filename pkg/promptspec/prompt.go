// Package promptspec implements the versioned Prompt Studio payload contracts.
package promptspec

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"math/big"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gowebpki/jcs"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// CompileOptions controls snippet scope and the publication commit message.
type CompileOptions struct {
	TenantID, ProjectID string
	AllowTenantShared   bool
	CommitMessage       string
}

type message ChatMessageTemplate

type wireMessage struct {
	message
	Required *bool `json:"required,omitempty"`
}

// MarshalJSON includes required for every placeholder.
func (m ChatMessageTemplate) MarshalJSON() ([]byte, error) {
	wire := wireMessage{message: message(m)}
	if m.Required || m.Role == RolePlaceholder {
		wire.Required = &m.Required
	}
	return jsonv2.Marshal(wire)
}

// UnmarshalJSON requires an explicit boolean required field for placeholders.
func (m *ChatMessageTemplate) UnmarshalJSON(data []byte) error {
	var w wireMessage
	if err := jsonv2.Unmarshal(data, &w); err != nil {
		return err
	}
	if w.Role == RolePlaceholder && w.Required == nil {
		return InvalidParameter.at("required", "a placeholder must declare whether it is required")
	}
	*m = ChatMessageTemplate(w.message)
	m.Required = w.Required != nil && *w.Required
	return nil
}

// CompileSnippet validates and hashes a publishable snippet.
func CompileSnippet(s SnippetSourcePayload, commit string) (SnippetVersionPayload, error) {
	var zero SnippetVersionPayload
	switch {
	case s.SchemaVersion != SnippetSchemaVersion:
		return zero, InvalidParameter.at("schemaVersion", "expected prompt-snippet/v1")
	case s.Category == "" || !utf8.ValidString(s.Category):
		return zero, InvalidParameter.at("category", "expected a nonempty UTF-8 category")
	case len(s.Content) > MaxCompiledBytes:
		return zero, PayloadTooLarge.at("content", "snippet exceeds 128 KiB")
	}
	if _, err := scanSnippet(s.Content); err != nil {
		return zero, err
	}
	v := SnippetVersionPayload{SnippetSourcePayload: s, CommitMessage: commit}
	return publish(&v, &v.ContentDigest, SnippetContentDigest, "snippet")
}

// CompilePrompt expands pinned snippets and validates and hashes the publishable payload.
func CompilePrompt(
	s PromptSourcePayload, resolved map[string]SnippetVersionPayload, opts CompileOptions,
) (PromptVersionPayload, error) {
	var zero PromptVersionPayload
	bad := InvalidParameter.at
	switch {
	case s.SchemaVersion != PromptSchemaVersion:
		return zero, bad("schemaVersion", "expected prompt/v1")
	case s.TemplateSyntax != TemplateSyntax:
		return zero, bad("templateSyntax", "expected mustache-strict/v1")
	}
	if err := validatePromptShape(s.PromptType, s.Body, "body.template", s.OutputSchema); err != nil {
		return zero, err
	}
	rules, err := parseVariablesSchema(s.VariablesSchema)
	if err != nil {
		return zero, err
	}
	if len(s.Snippets) != len(resolved) {
		return zero, SnippetReferenceInvalid.at("snippets", "resolved snippets must match the reference table")
	}
	parts := make(map[string]snippetPart, len(s.Snippets))
	for _, name := range keys(s.Snippets) {
		r, sv := s.Snippets[name], resolved[name]
		if !validIdentifier(name) {
			return zero, SnippetReferenceInvalid.at("snippets", "invalid snippet alias")
		}
		if err := ValidateSnippetRefURI(
			r.ArtifactURI, opts.TenantID, opts.ProjectID, opts.AllowTenantShared,
		); err != nil {
			return zero, err
		}
		path := "snippets." + name
		switch {
		case sv.SchemaVersion != SnippetSchemaVersion || !digestPattern.MatchString(r.ContentDigest) || r.ContentDigest != sv.ContentDigest:
			return zero, SnippetReferenceInvalid.at(path, "invalid resolved snippet or digest mismatch")
		case len(sv.Content) > MaxCompiledBytes:
			return zero, PayloadTooLarge.at(path, "snippet exceeds 128 KiB")
		}
		if dig, err := SnippetContentDigest(sv); err != nil || dig != r.ContentDigest {
			return zero, SnippetReferenceInvalid.at(
				path, "resolved snippet content does not match its digest",
			)
		}
		tokens, err := scanSnippet(sv.Content)
		if err != nil {
			return zero, err
		}
		parts[name] = snippetPart{text: sv.Content, tokens: tokens}
	}
	c := expansion{
		vars: rules.props, parts: parts, usedVars: map[string]bool{},
		usedSnippets: map[string]bool{}, remaining: MaxCompiledBytes,
	}
	v := PromptVersionPayload{PromptSourcePayload: s, CommitMessage: opts.CommitMessage}
	expand := func(src, path, outPath string) (string, error) {
		text, err := transform(src, path, nil, &c, c.remaining)
		if err != nil {
			return "", err
		}
		if path != outPath && strings.TrimSpace(text) == "" {
			return "", bad(outPath, "text prompts require a nonempty compiled template")
		}
		return text, scanSecrets(text, outPath)
	}
	if s.PromptType == TypeText {
		v.CompiledTemplate, err = expand(s.Body.Template, "body.template", "compiledTemplate")
	} else {
		v.CompiledMessages = slices.Clone(s.Body.Messages)
		for i, m := range v.CompiledMessages {
			if m.Role != RolePlaceholder {
				p := fmt.Sprintf("body.messages[%d].template", i)
				if v.CompiledMessages[i].Template, err = expand(m.Template, p, p); err != nil {
					break
				}
			}
		}
	}
	if err != nil {
		return zero, err
	}
	if len(c.usedSnippets) != len(parts) {
		return zero, SnippetReferenceInvalid.at("snippets", "declared snippet is not referenced")
	}
	for _, name := range keys(rules.props) {
		if !c.usedVars[name] {
			return zero, InvalidVariablesSchema.at(propsPath+"."+name, "undeclared or unused variable")
		}
	}
	return publish(&v, &v.ContentDigest, PromptContentDigest, "prompt")
}

func publish[T any](v *T, dst *string, digest func(T) (string, error), label string) (T, error) {
	var zero T
	hash, err := digest(*v)
	if err != nil {
		return zero, InvalidParameter.at("contentDigest", label+" cannot be encoded as canonical JSON")
	}
	*dst = hash
	wire, err := json.Marshal(v)
	switch {
	case err != nil:
		return zero, InvalidParameter.at("", "invalid JSON payload")
	case len(wire) > maxPayloadBytes:
		return zero, PayloadTooLarge.at("", "version payload exceeds 256 KiB")
	}
	data, err := CanonicalJSON(v)
	if err != nil {
		return zero, InvalidParameter.at("", "invalid canonical JSON payload")
	}
	if err := ScanSecrets(string(data)); err != nil {
		return zero, err
	}
	return *v, nil
}

func messageRole(r string) bool { return r == RoleSystem || r == RoleUser || r == RoleAssistant }

func compiledMessages(p PromptVersionPayload) []ChatMessageTemplate {
	if p.PromptType == TypeText {
		return []ChatMessageTemplate{{Template: p.CompiledTemplate}}
	}
	return p.CompiledMessages
}

func validatePromptShape(kind PromptType, b PromptBody, path string, output map[string]any) error {
	bad := InvalidParameter.at
	switch {
	case kind == TypeText && strings.TrimSpace(b.Template) == "":
		return bad(path, "text prompts require a nonempty template")
	case kind == TypeText && len(output) != 0:
		return bad("outputSchema", "outputSchema is only supported for chat prompts")
	case kind == TypeText && len(b.Messages) != 0:
		return bad("messages", "text prompts cannot contain messages")
	case kind == TypeText:
		return nil
	case kind != TypeChat:
		return bad("promptType", "expected text or chat")
	case b.Template != "" || len(b.Messages) == 0:
		return bad("messages", "chat prompts require a message list")
	}
	names := map[string]bool{}
	for i, m := range b.Messages {
		path := fmt.Sprintf("messages[%d]", i)
		switch {
		case m.Role == RolePlaceholder:
			if !validIdentifier(m.Name) || m.Template != "" || names[m.Name] {
				return bad(path, "placeholder requires a unique name and no template")
			}
			names[m.Name] = true
		case !messageRole(m.Role):
			return bad(path+".role", "unsupported chat role")
		case m.Name != "" || m.Required:
			return bad(path, "name and required are only supported for placeholders")
		}
	}
	return nil
}

type snippetPart struct {
	text   string
	tokens []token
}

type expansion struct {
	vars                   map[string]*variableRule
	parts                  map[string]snippetPart
	usedVars, usedSnippets map[string]bool
	remaining              int
}

func transform(src, path string, values map[string]any, c *expansion, limit int) (string, error) {
	tokens, err := scanTemplate(src, path)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	var expected []token
	pos := 0
	tooLarge := PayloadTooLarge.at(path, "rendered prompt exceeds byte limit")
	if c != nil {
		tooLarge = PayloadTooLarge.at(path, "compiled prompt exceeds 128 KiB")
	}
	for _, t := range tokens {
		text, at := src[t.start:t.end], out.Len()+t.start-pos
		if at > limit {
			return "", tooLarge
		}
		switch {
		case c != nil && t.snippet:
			p, ok := c.parts[t.name]
			if !ok {
				return "", SnippetReferenceInvalid.at(path, "template references an undeclared snippet")
			}
			c.usedSnippets[t.name], text = true, p.text
			for _, part := range p.tokens {
				part.start, part.end = part.start+at, part.end+at
				expected = append(expected, part)
			}
		case c != nil:
			if t.name != "" && c.vars[t.name] == nil {
				return "", InvalidVariablesSchema.at(propsPath+"."+t.name, "undeclared variable")
			}
			c.usedVars[t.name] = true
			expected = append(expected, token{start: at, end: at + len(text), name: t.name})
		case t.snippet:
			return "", InvalidPromptSyntax.at(path, "compiled template contains a snippet reference")
		case t.name == "":
			text = "{{"
		case values[t.name] == nil:
			return "", InvalidPromptVariables.at("variables."+t.name, "variable is missing or null")
		default:
			var fits bool
			text, fits = formatValue(values[t.name], limit-at)
			if !fits {
				return "", tooLarge
			}
		}
		if len(text) > limit-at {
			return "", tooLarge
		}
		out.WriteString(src[pos:t.start])
		out.WriteString(text)
		pos = t.end
	}
	if len(src)-pos > limit-out.Len() {
		return "", tooLarge
	}
	out.WriteString(src[pos:])
	text := out.String()
	if c != nil {
		c.remaining -= len(text)
		if len(c.parts) > 0 {
			if actual, err := scanTemplate(text, path); err != nil || !slices.Equal(actual, expected) {
				return "", InvalidPromptSyntax.at(path, "snippet expansion alters template syntax")
			}
		}
	}
	return text, nil
}

// RenderText renders a compiled text prompt and its manifest.
func RenderText(p PromptVersionPayload, defaults, values map[string]any) (string, RenderManifest, error) {
	if p.PromptType != TypeText {
		return "", RenderManifest{}, InvalidParameter.at("promptType", "RenderText requires a text prompt")
	}
	out, m, err := RenderBounded(p, defaults, values, nil, math.MaxInt)
	if err != nil {
		return "", m, err
	}
	return out[0].Content, m, nil
}

// RenderChat renders a compiled chat prompt with named message placeholders.
func RenderChat(
	p PromptVersionPayload, defaults, values map[string]any, slots map[string][]RenderedMessage,
) ([]RenderedMessage, RenderManifest, error) {
	if p.PromptType != TypeChat {
		return nil, RenderManifest{}, InvalidParameter.at("promptType", "RenderChat requires a chat prompt")
	}
	return RenderBounded(p, defaults, values, slots, math.MaxInt)
}

// RenderBounded renders text as a system message or expands chat messages.
// The byte limit includes every role and content, including placeholder history.
func RenderBounded(
	p PromptVersionPayload, defaults, values map[string]any, slots map[string][]RenderedMessage, limit int,
) ([]RenderedMessage, RenderManifest, error) {
	var zero RenderManifest
	bad := InvalidPromptVariables.at
	if p.SchemaVersion != PromptSchemaVersion || p.TemplateSyntax != TemplateSyntax {
		return nil, zero, InvalidParameter.at("schemaVersion", "unsupported schema version or template syntax")
	}
	body := PromptBody{Template: p.CompiledTemplate, Messages: p.CompiledMessages}
	if err := validatePromptShape(p.PromptType, body, "compiledTemplate", p.OutputSchema); err != nil {
		return nil, zero, err
	}
	merged, err := MergeVariables(p.VariablesSchema, defaults, values)
	if err != nil {
		return nil, zero, err
	}
	messages := compiledMessages(p)
	out := make([]RenderedMessage, 0, len(messages))
	for i, m := range messages {
		if m.Role == RolePlaceholder {
			history, path := slots[m.Name], "placeholders."+m.Name
			if m.Required && history == nil {
				return nil, zero, bad(path, "required placeholder is missing")
			}
			for _, h := range history {
				if !messageRole(h.Role) {
					return nil, zero, bad(path, "invalid message role")
				}
				if len(h.Role)+len(h.Content) > limit {
					return nil, zero, PayloadTooLarge.at(path, "rendered prompt exceeds byte limit")
				}
				limit -= len(h.Role) + len(h.Content)
			}
			out = append(out, history...)
			continue
		}
		path := "compiledTemplate"
		if p.PromptType == TypeChat {
			path = fmt.Sprintf("compiledMessages[%d].template", i)
		}
		if p.PromptType == TypeText {
			m.Role = RoleSystem
		}
		if len(m.Role) > limit {
			return nil, zero, PayloadTooLarge.at(path, "rendered prompt exceeds byte limit")
		}
		limit -= len(m.Role)
		text, err := transform(m.Template, path, merged, nil, limit)
		if err != nil {
			return nil, zero, err
		}
		limit -= len(text)
		out = append(out, RenderedMessage{Role: m.Role, Content: text})
	}
	digest, err := VariablesDigest(merged)
	if err != nil {
		return nil, zero, bad("variables", "variables cannot be encoded as canonical JSON")
	}
	uris := make([]string, 0, len(p.Snippets))
	for _, name := range keys(p.Snippets) {
		uris = append(uris, p.Snippets[name].ArtifactURI)
	}
	return out, RenderManifest{VariablesDigest: digest, SnippetURIs: uris}, nil
}

var (
	identifier  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	expressions = regexp.MustCompile(`\\\{\{|\{\{(?s:(.*?))\}\}|\{\{`)
	secrets     = [][2]any{
		{"PEM private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
		{"Forge API key", regexp.MustCompile(`ftk_[A-Za-z0-9_-]{16,}`)},
		{"model provider API key", regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`)},
		{"AWS access key", regexp.MustCompile(`AKIA[0-9A-Z]{16}`)},
		{"GitHub token", regexp.MustCompile(`gh[po]_[A-Za-z0-9]{36}`)},
		{
			"Bearer JWT",
			regexp.MustCompile(
				`(?i:\bBearer)[ \t]+eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{16,}`,
			),
		},
		{
			"Authorization Bearer token",
			regexp.MustCompile(
				`(?i:\bAuthorization)["\\]*\s*:\s*["\\]*(?i:Bearer)[ \t]+[A-Za-z0-9_~+./-]{32,}=*`,
			),
		},
	}
)

type token struct {
	start, end int
	name       string
	snippet    bool
}

func validIdentifier(name string) bool { return identifier.MatchString(name) }

func scanTemplate(source, path string) ([]token, error) {
	bad := InvalidPromptSyntax.at
	if !utf8.ValidString(source) {
		return nil, bad(path, "template must be valid UTF-8")
	}
	var tokens []token
	for pos := 0; pos < len(source); {
		m := expressions.FindStringSubmatchIndex(source[pos:])
		if m == nil {
			break
		}
		t := token{start: pos + m[0], end: pos + m[1]}
		if source[t.start] != '\\' {
			if m[2] < 0 {
				return nil, bad(path, "unclosed template expression")
			}
			name, snippet := strings.CutPrefix(source[pos+m[2]:pos+m[3]], ">")
			t.name, t.snippet = strings.Trim(name, " \t\r\n\f"), snippet
			if !validIdentifier(t.name) {
				return nil, bad(path, "invalid template expression")
			}
		}
		tokens, pos = append(tokens, t), t.end
	}
	return tokens, nil
}

func scanSnippet(text string) ([]token, error) {
	tokens, err := scanTemplate(text, "content")
	if slices.ContainsFunc(tokens, func(t token) bool { return t.name != "" }) {
		return nil, InvalidPromptSyntax.at("content", "snippets may only contain static text")
	}
	return tokens, err
}

func formatValue(value any, limit int) (string, bool) {
	switch v := variableValue(value, false).(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case float64:
		text, _ := jcs.NumberToJSON(v)
		return text, true
	case []any:
		// Check separators and contents before allocating a joined string.
		limit -= max(0, len(v)-1)
		for _, s := range v {
			limit -= len(s.(string))
			if limit < 0 {
				return "", false
			}
		}
		items := make([]string, len(v))
		for i, s := range v {
			items[i] = s.(string)
		}
		return strings.Join(items, "\n"), true
	}
	return "", true
}

// ScanSecrets reports a credential type without exposing the matched value.
func ScanSecrets(text string) error { return scanSecrets(text, "") }

func scanSecrets(text, path string) error {
	for _, c := range secrets {
		if c[1].(*regexp.Regexp).MatchString(text) {
			return SecretDetected.at(path, "detected "+c[0].(string))
		}
	}
	return nil
}

const (
	varsPath  = "variablesSchema"
	propsPath = varsPath + ".properties"
)

type variableSchema struct {
	props    map[string]*variableRule
	required map[string]bool
	closed   bool
}

type variableRule struct {
	typ      string
	items    *variableRule
	fallback any
	min, max float64
	*jsonschema.Schema
}

func keys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

// ValidateVariablesSchema validates the supported variable schema and its defaults.
func ValidateVariablesSchema(raw map[string]any) error {
	_, err := parseVariablesSchema(raw)
	return err
}

func parseVariablesSchema(raw map[string]any) (*variableSchema, error) {
	bad := InvalidVariablesSchema.at
	s := &variableSchema{props: map[string]*variableRule{}, required: map[string]bool{}}
	compiler := jsonschema.NewCompiler()
	if raw["type"] != "object" {
		return nil, bad(varsPath+".type", "expected object")
	}
	for _, key := range keys(raw) {
		v, path := raw[key], varsPath+"."+key
		switch key {
		case "type":
		case "properties":
			fields, _ := v.(map[string]any)
			if typed, ok := v.(map[string]map[string]any); ok && typed != nil {
				fields = make(map[string]any, len(typed))
				for k, v := range typed {
					fields[k] = v
				}
			}
			if fields == nil {
				return nil, bad(path, "expected an object")
			}
			for _, name := range keys(fields) {
				if !validIdentifier(name) {
					return nil, bad(propsPath, "invalid variable name")
				}
				rule, err := parseRule(compiler, fields[name], propsPath+"."+name, false)
				if err != nil {
					return nil, err
				}
				s.props[name] = rule
			}
		case "additionalProperties":
			allow, ok := v.(bool)
			if !ok {
				return nil, bad(path, "expected a boolean")
			}
			s.closed = !allow
		case "required":
			names, ok := variableValue(v, false).([]any)
			if !ok {
				return nil, bad(path, "expected an array of variable names")
			}
			for _, n := range names {
				name := n.(string)
				if s.required[name] {
					return nil, bad(path, "duplicate variable name")
				}
				s.required[name] = true
			}
		default:
			return nil, bad(varsPath, "unsupported object schema keyword")
		}
	}
	for n := range s.required {
		if s.props[n] == nil {
			return nil, bad(varsPath+".required", "required variables must be declared in properties")
		}
	}
	return s, nil
}

var (
	kinds = map[string]reflect.Kind{
		"string":  reflect.String,
		"boolean": reflect.Bool,
		"array":   reflect.Slice,
		"number":  reflect.Float64,
		"integer": reflect.Float64,
	}
	boundTypes = map[string]string{"Length": "string", "Items": "array", "imum": "number"}
)

func parseRule(c *jsonschema.Compiler, raw any, path string, item bool) (*variableRule, error) {
	bad := InvalidVariablesSchema.at
	fields, ok := raw.(map[string]any)
	typ, _ := fields["type"].(string)
	switch {
	case !ok:
		return nil, bad(path, "expected an object")
	case kinds[typ] == reflect.Invalid:
		return nil, bad(path+".type", "unsupported variable type")
	case item && typ != "string":
		return nil, bad(path+".type", "array items must be strings")
	}
	r := &variableRule{typ: typ, min: math.Inf(-1), max: math.Inf(1)}
	if typ == "string" || typ == "array" {
		r.min = 0
	}
	doc := map[string]any{"type": typ}
	resource := "https://promptspec.invalid/" + path
	for _, key := range keys(fields) {
		value, loc := fields[key], path+"."+key
		switch key {
		case "type":
		case "items":
			if typ != "array" {
				return nil, bad(loc, "items requires type array")
			}
			child, err := parseRule(c, value, loc, true)
			if err != nil {
				return nil, err
			}
			r.items, doc[key] = child, map[string]any{"$ref": child.Location}
		case "default":
			r.fallback, doc[key] = value, variableValue(value, typ == "integer")
		case "const", "enum":
			norm := func(v any) any { return variableValue(v, typ == "integer") }
			if key == "const" {
				v := norm(value)
				if reflect.ValueOf(v).Kind() != kinds[typ] {
					return nil, bad(loc, "expected a value of the declared type")
				}
				doc[key] = v
			} else {
				src := reflect.ValueOf(value)
				if (src.Kind() != reflect.Slice && src.Kind() != reflect.Array) || src.Len() == 0 {
					return nil, bad(loc, "expected a nonempty array")
				}
				values, seen := make([]any, src.Len()), map[string]bool{}
				for i := range values {
					v := norm(src.Index(i).Interface())
					if reflect.ValueOf(v).Kind() != kinds[typ] {
						return nil, bad(loc, "expected values of the declared type")
					}
					data, err := CanonicalJSON(v)
					switch {
					case err != nil:
						return nil, bad(loc, "enum value cannot be encoded as canonical JSON")
					case seen[string(data)]:
						return nil, bad(loc, "enum values must be unique")
					}
					values[i], seen[string(data)] = v, true
				}
				doc[key] = values
			}
		case "minLength", "maxLength", "minimum", "maximum", "minItems", "maxItems":
			kind := boundTypes[key[3:]]
			count := kind != "number"
			n, ok := variableValue(value, false).(float64)
			switch {
			case !ok:
				return nil, bad(loc, "expected a finite number")
			case count && (n < 0 || variableValue(value, true) == nil):
				return nil, bad(loc, "expected a nonnegative integer")
			case !count && typ != "number" && typ != "integer":
				return nil, bad(loc, "numeric bound requires number or integer")
			case count && typ != kind:
				return nil, bad(loc, "bound requires "+kind)
			}
			if key[:3] == "min" {
				r.min = n
			} else {
				r.max = n
			}
			doc[key] = n
			if count && n >= float64(math.MaxInt) {
				doc[key] = math.MaxInt
			}
		default:
			return nil, bad(path, "unsupported variable schema keyword")
		}
	}
	switch {
	case typ == "array" && r.items == nil:
		return nil, bad(path+".items", "array variables must declare string items")
	case r.min > r.max:
		return nil, bad(path, "minimum exceeds maximum")
	}
	if err := c.AddResource(resource, doc); err != nil {
		return nil, bad(path, "cannot load the variable schema")
	}
	compiled, err := c.Compile(resource)
	switch {
	case err != nil:
		return nil, bad(path, "cannot compile the variable schema")
	case compiled.Default != nil && compiled.Validate(*compiled.Default) != nil:
		return nil, bad(path+".default", "default violates the variable schema")
	}
	r.Schema = compiled
	return r, nil
}

var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// variableValue converts native values to the renderable JSON subset.
func variableValue(value any, integer bool) any {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		if utf8.ValidString(v) {
			return v
		}
	case []string, []any:
		rv := reflect.ValueOf(v)
		if rv.IsNil() {
			return nil
		}
		out := make([]any, rv.Len())
		for i := range out {
			s, ok := rv.Index(i).Interface().(string)
			if !ok || !utf8.ValidString(s) {
				return nil
			}
			out[i] = s
		}
		return out
	case json.Number:
		n, err := v.Float64()
		switch {
		case err != nil || !jsonNumber.MatchString(string(v)):
			return nil
		case !integer:
			return n
		case n == 0:
			mantissa, _, _ := strings.Cut(strings.ToLower(string(v)), "e")
			if strings.Trim(mantissa, "-0.") == "" {
				return n
			}
		default:
			if exact, ok := new(big.Rat).SetString(string(v)); ok && exact.IsInt() {
				return n
			}
		}
	default:
		rv := reflect.ValueOf(v)
		switch {
		case rv.CanInt():
			return float64(rv.Int())
		case rv.CanUint():
			return float64(rv.Uint())
		case rv.CanFloat():
			n, _ := strconv.ParseFloat(strconv.FormatFloat(rv.Float(), 'g', -1, rv.Type().Bits()), 64)
			if !math.IsNaN(n) && !math.IsInf(n, 0) && (!integer || math.Trunc(n) == n) {
				return n
			}
		}
	}
	return nil
}

func (r *variableRule) accepts(value any) bool {
	return r.Validate(variableValue(value, r.typ == "integer")) == nil
}

// MergeVariables overlays schema defaults, caller defaults, and runtime values.
func MergeVariables(raw, defaults, runtime map[string]any) (map[string]any, error) {
	s, err := parseVariablesSchema(raw)
	if err != nil {
		return nil, err
	}
	bad := InvalidPromptVariables.at
	values := map[string]any{}
	for n, r := range s.props {
		if r.Default != nil {
			values[n] = r.fallback
		}
	}
	maps.Copy(values, defaults)
	maps.Copy(values, runtime)
	for _, n := range keys(values) {
		r, v := s.props[n], values[n]
		switch {
		case r != nil:
			if !r.accepts(v) {
				return nil, bad("variables."+n, "value violates the variable schema")
			}
		case s.closed:
			return nil, bad("variables", "additional variables are not allowed")
		case variableValue(v, false) == nil:
			return nil, bad("variables", "unsupported variable value")
		}
	}
	for _, n := range keys(s.required) {
		if _, ok := values[n]; !ok {
			return nil, bad("variables."+n, "required variable is missing")
		}
	}
	return values, nil
}

// PromptType identifies the shape of a prompt body.
type PromptType string

const (
	TypeText             PromptType = "text"               // TypeText selects a single text template.
	TypeChat             PromptType = "chat"               // TypeChat selects ordered chat templates.
	PromptSchemaVersion             = "prompt/v1"          // PromptSchemaVersion identifies the prompt payload schema.
	SnippetSchemaVersion            = "prompt-snippet/v1"  // SnippetSchemaVersion identifies the snippet payload schema.
	TemplateSyntax                  = "mustache-strict/v1" // TemplateSyntax identifies the supported Mustache subset.
	MaxCompiledBytes                = 128 << 10            // MaxCompiledBytes limits a compiled body or snippet to 128 KiB.
	maxPayloadBytes                 = 256 << 10
	RoleSystem                      = "system"      // RoleSystem identifies a system instruction.
	RoleUser                        = "user"        // RoleUser identifies a user message.
	RoleAssistant                   = "assistant"   // RoleAssistant identifies an assistant message.
	RolePlaceholder                 = "placeholder" // RolePlaceholder identifies a slot for caller-supplied messages.
)

// ChatMessageTemplate is a message template or a named slot for history.
type ChatMessageTemplate struct {
	Role     string `json:"role"`
	Template string `json:"template,omitempty"`
	Name     string `json:"name,omitempty"`
	Required bool   `json:"required,omitzero"`
}

// RenderedMessage is a chat message with final content.
type RenderedMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// PromptBody holds the text or chat source templates for a prompt.
type PromptBody struct {
	Template string                `json:"template,omitempty"`
	Messages []ChatMessageTemplate `json:"messages,omitempty"`
}

// SnippetRef pins a snippet dependency to an immutable version and digest.
type SnippetRef struct {
	ArtifactURI   string `json:"artifactURI"`
	ContentDigest string `json:"contentDigest"`
}

// PromptSourcePayload is the authoring payload consumed by CompilePrompt.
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

// PromptVersionPayload is the compiled, publishable prompt payload.
type PromptVersionPayload struct {
	PromptSourcePayload
	CompiledTemplate string                `json:"compiledTemplate,omitzero"`
	CompiledMessages []ChatMessageTemplate `json:"compiledMessages,omitempty"`
	CommitMessage    string                `json:"commitMessage"`
	ContentDigest    string                `json:"contentDigest"`
}

// SnippetSourcePayload is the authoring payload consumed by CompileSnippet.
type SnippetSourcePayload struct {
	SchemaVersion string `json:"schemaVersion"`
	Category      string `json:"category"`
	Content       string `json:"content"`
}

// SnippetVersionPayload is the validated, publishable snippet payload.
type SnippetVersionPayload struct {
	SnippetSourcePayload
	CommitMessage string `json:"commitMessage"`
	ContentDigest string `json:"contentDigest"`
}

// RenderManifest records the variables digest and snippet URIs in alias order.
type RenderManifest struct {
	VariablesDigest string   `json:"variablesDigest"`
	SnippetURIs     []string `json:"snippetURIs"`
}

// ErrorCode identifies a class of Prompt Studio contract errors.
type ErrorCode string

const (
	InvalidParameter        ErrorCode = "InvalidParameter"        // InvalidParameter reports an invalid argument or payload field.
	InvalidPromptSyntax     ErrorCode = "InvalidPromptSyntax"     // InvalidPromptSyntax reports unsupported template syntax.
	InvalidVariablesSchema  ErrorCode = "InvalidVariablesSchema"  // InvalidVariablesSchema reports an invalid variables schema.
	InvalidPromptVariables  ErrorCode = "InvalidPromptVariables"  // InvalidPromptVariables reports invalid or missing render inputs.
	SnippetReferenceInvalid ErrorCode = "SnippetReferenceInvalid" // SnippetReferenceInvalid reports an invalid snippet dependency.
	SecretDetected          ErrorCode = "SecretDetected"          // SecretDetected reports a credential match.
	PayloadTooLarge         ErrorCode = "PayloadTooLarge"         // PayloadTooLarge reports a size limit violation.
)

// Error carries a stable code and identifies the field that failed validation.
type Error struct {
	Code    ErrorCode `json:"code"`
	Path    string    `json:"path,omitempty"`
	Message string    `json:"message"`
}

// Error formats the code, optional field path, and message.
func (e *Error) Error() string {
	if e.Path != "" {
		return string(e.Code) + ": " + e.Path + ": " + e.Message
	}
	return string(e.Code) + ": " + e.Message
}

func (c ErrorCode) at(path, msg string) *Error { return &Error{Code: c, Path: path, Message: msg} }

// ArtifactURI identifies an artifact and version or alias in a tenant or project.
type ArtifactURI struct{ TenantID, ProjectID, ArtifactType, ArtifactID, VersionID, Alias string }

var (
	tenantID      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	artifactName  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// ParseArtifactURI parses a tenant- or project-scoped artifact reference.
func ParseArtifactURI(raw string) (ArtifactURI, error) {
	bad := InvalidParameter.at("artifactURI", "expected an artifact version or alias URI")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "artifact" || u.User != nil || !tenantID.MatchString(u.Host) ||
		strings.ContainsAny(raw, "?#") {
		return ArtifactURI{}, bad
	}
	parts := strings.Split(u.EscapedPath(), "/")
	if len(parts) != 6 && len(parts) != 8 {
		return ArtifactURI{}, bad
	}
	parts = parts[1:]
	for i, part := range parts {
		p, err := url.PathUnescape(part)
		badCh := strings.ContainsAny(p, "/\\") || strings.ContainsFunc(p, unicode.IsControl)
		if err != nil || p == "" || p == "." || p == ".." || !utf8.ValidString(p) ||
			strings.TrimSpace(p) != p ||
			badCh {
			return ArtifactURI{}, bad
		}
		parts[i] = p
	}
	out := ArtifactURI{TenantID: u.Host}
	if len(parts) == 7 {
		if parts[0] != "projects" || utf8.RuneCountInString(parts[1]) > 64 {
			return ArtifactURI{}, bad
		}
		out.ProjectID, parts = parts[1], parts[2:]
	}
	switch {
	case parts[0] != "artifacts" || !artifactName.MatchString(parts[1]) || len(parts[2]) > 36:
		return ArtifactURI{}, bad
	case parts[3] == "versions" && len(parts[4]) <= 36:
		out.VersionID = parts[4]
	case parts[3] == "aliases" && artifactName.MatchString(parts[4]):
		out.Alias = parts[4]
	default:
		return ArtifactURI{}, bad
	}
	out.ArtifactType, out.ArtifactID = parts[1], parts[2]
	return out, nil
}

// ValidateAgentPromptURI accepts prompt versions and staging, preview, or production aliases.
func ValidateAgentPromptURI(raw string) error {
	u, err := ParseArtifactURI(raw)
	switch {
	case err != nil:
		return err
	case u.ArtifactType != "prompt":
		return InvalidParameter.at("artifactURI", "expected a prompt artifact URI")
	case u.VersionID != "" || u.Alias == "staging" || u.Alias == "preview" || u.Alias == "production":
		return nil
	}
	return InvalidParameter.at("artifactURI", "prompt aliases must be staging, preview or production")
}

// ValidateSnippetRefURI requires an immutable snippet version in the permitted scope.
func ValidateSnippetRefURI(raw, tenant, project string, shared bool) error {
	u, err := ParseArtifactURI(raw)
	if err != nil || u.ArtifactType != "prompt-snippet" || u.VersionID == "" {
		return SnippetReferenceInvalid.at("artifactURI", "expected an immutable prompt-snippet version URI")
	}
	if u.TenantID != tenant || (u.ProjectID == "" && !shared) || (u.ProjectID != "" && u.ProjectID != project) {
		return SnippetReferenceInvalid.at("artifactURI", "snippet is outside the allowed scope")
	}
	return nil
}

// CanonicalJSON encodes a Go value using RFC 8785, preserving nil maps and slices as null.
func CanonicalJSON(v any) ([]byte, error) {
	data, err := jsonv2.Marshal(v, jsonv2.FormatNilMapAsNull(true), jsonv2.FormatNilSliceAsNull(true))
	if err == nil {
		data, err = jcs.Transform(data)
	}
	if err != nil {
		return nil, fmt.Errorf("canonical JSON: %w", err)
	}
	return data, nil
}

// SHA256Digest hashes the RFC 8785 encoding with the sha256: prefix.
func SHA256Digest(v any) (string, error) {
	data, err := CanonicalJSON(v)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data)), nil
}

// PromptContentDigest hashes the prompt type, compiled body, variables schema, and output schema.
func PromptContentDigest(p PromptVersionPayload) (string, error) {
	data := map[string]any{
		"promptType": p.PromptType, "variablesSchema": p.VariablesSchema,
		"outputSchema": nonemptySchema(p.OutputSchema),
	}
	switch p.PromptType {
	case TypeText:
		data["compiledTemplate"] = p.CompiledTemplate
	case TypeChat:
		data["compiledMessages"] = p.CompiledMessages
	default:
		return "", InvalidParameter.at("promptType", "expected text or chat")
	}
	return SHA256Digest(data)
}

// SnippetContentDigest hashes a snippet's category and content.
func SnippetContentDigest(s SnippetVersionPayload) (string, error) {
	return SHA256Digest(map[string]string{"category": s.Category, "content": s.Content})
}

// VariablesDigest hashes a variable map, treating nil as an empty object.
func VariablesDigest(v map[string]any) (string, error) {
	if v == nil {
		v = map[string]any{}
	}
	return SHA256Digest(v)
}

func nonemptySchema(v map[string]any) map[string]any {
	if len(v) == 0 {
		return nil
	}
	return v
}

// CompatibilityIssue describes a breaking change or advisory.
type CompatibilityIssue struct {
	Code    string `json:"code"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

// CompatibilityResult records changes to a caller's prompt contract.
type CompatibilityResult struct {
	Compatible      bool                 `json:"compatible"`
	BreakingChanges []CompatibilityIssue `json:"breakingChanges"`
	Warnings        []CompatibilityIssue `json:"warnings"`
}

func (r *CompatibilityResult) add(code, path, msg string) {
	r.BreakingChanges = append(r.BreakingChanges, CompatibilityIssue{Code: code, Path: path, Message: msg})
}

// CheckCompatibility compares current callers' contract with the target version.
func CheckCompatibility(current, target PromptVersionPayload) CompatibilityResult {
	r := CompatibilityResult{BreakingChanges: []CompatibilityIssue{}, Warnings: []CompatibilityIssue{}}
	if current.PromptType != target.PromptType {
		r.add("PromptTypeChanged", "promptType", "prompt type changed")
	}
	parse := func(p PromptVersionPayload, side string) *variableSchema {
		s, err := parseVariablesSchema(p.VariablesSchema)
		if err != nil {
			r.add(string(InvalidVariablesSchema), side+".variablesSchema", err.Error())
		}
		return s
	}
	old, next := parse(current, "current"), parse(target, "target")
	oldRefs, oldSlots := r.inspect(current, old, "current")
	nextRefs, nextSlots := r.inspect(target, next, "target")
	if old != nil && next != nil {
		r.compare(old, next, oldRefs, nextRefs)
	}
	if current.PromptType == TypeChat && target.PromptType == TypeChat {
		for _, name := range keys(oldSlots) {
			if _, ok := nextSlots[name]; !ok {
				r.add("PlaceholderRemoved", "compiledMessages."+name, "placeholder removed")
			}
		}
		for _, name := range keys(nextSlots) {
			if nextSlots[name] && !oldSlots[name] {
				p := "compiledMessages." + name
				r.add("RequiredPlaceholderAdded", p, "required placeholder added")
			}
		}
		a, e1 := CanonicalJSON(nonemptySchema(current.OutputSchema))
		b, e2 := CanonicalJSON(nonemptySchema(target.OutputSchema))
		if e1 != nil || e2 != nil {
			r.add("InvalidOutputSchema", "outputSchema", "invalid output schema JSON")
		} else if !bytes.Equal(a, b) {
			msg := "output schema changed"
			r.Warnings = []CompatibilityIssue{
				{Code: "OutputSchemaChanged", Path: "outputSchema", Message: msg},
			}
		}
	}
	r.Compatible = len(r.BreakingChanges) == 0
	return r
}

func (r *CompatibilityResult) inspect(p PromptVersionPayload, s *variableSchema, side string) (
	map[string]bool, map[string]bool,
) {
	refs, slots, path := map[string]bool{}, map[string]bool{}, side+".compiledTemplate"
	body := PromptBody{Template: p.CompiledTemplate, Messages: p.CompiledMessages}
	if err := validatePromptShape(p.PromptType, body, path, p.OutputSchema); err != nil {
		r.add(string(InvalidParameter), side, err.Error())
		return refs, slots
	}
	if p.PromptType == TypeChat {
		path = side + ".compiledMessages"
	}
	for _, m := range compiledMessages(p) {
		if m.Role == RolePlaceholder {
			slots[m.Name] = m.Required
			continue
		}
		tokens, err := scanTemplate(m.Template, path)
		if err != nil {
			r.add(string(InvalidPromptSyntax), path, err.Error())
		}
		for _, t := range tokens {
			if t.snippet {
				r.add(string(InvalidPromptSyntax), path, "snippet reference in compiled template")
			} else if t.name != "" {
				refs[t.name] = true
				if s != nil && s.props[t.name] == nil {
					r.add(string(InvalidVariablesSchema), path, "undeclared variable")
				}
			}
		}
	}
	return refs, slots
}

func (r *CompatibilityResult) compare(old, next *variableSchema, oldRefs, nextRefs map[string]bool) {
	if !old.closed && next.closed {
		p := varsPath + ".additionalProperties"
		r.add("AdditionalPropertiesDisallowed", p, "additional properties disallowed")
	}
	const prefix = varsPath + ".properties."
	for _, name := range keys(next.props) {
		a, b, path := old.props[name], next.props[name], prefix+name
		req, wasReq, noDef := next.required[name], old.required[name], b.Default == nil
		hadDef := a != nil && a.Default != nil
		switch {
		case req && !wasReq:
			r.add("RequiredVariableAdded", path, "variable became required")
		case nextRefs[name] && !req && noDef && (a == nil || !oldRefs[name] && !wasReq || hadDef):
			r.add("TemplateVariableRequired", path, "referenced variable needs default")
		case req && noDef && hadDef:
			r.add("VariableDefaultRemoved", path, "default removed for required variable")
		}
		switch {
		case a != nil && a.typ != b.typ:
			r.add("VariableTypeChanged", path, "variable type changed")
		case a != nil && tightened(a, b):
			r.add("VariableConstraintTightened", path, "variable constraint tightened")
		}
	}
	if next.closed {
		for _, name := range keys(old.props) {
			if next.props[name] == nil {
				r.add("VariableRemoved", prefix+name, "declared variable removed")
			}
		}
	}
}

func tightened(a, b *variableRule) bool {
	switch {
	case a.Const != nil:
		return a.accepts(*a.Const) && !b.accepts(*a.Const)
	case a.Enum != nil:
		return slices.ContainsFunc(a.Enum.Values, func(v any) bool { return a.accepts(v) && !b.accepts(v) })
	case a.typ == "boolean":
		return !b.accepts(true) || !b.accepts(false)
	case b.Const != nil || b.Enum != nil:
		return true
	}
	return b.min > a.min || b.max < a.max || a.items != nil && a.max > 0 && tightened(a.items, b.items)
}
