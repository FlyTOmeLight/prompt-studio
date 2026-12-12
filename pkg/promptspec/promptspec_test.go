package promptspec

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestPromptSpec(t *testing.T) {
	eq := func(got, want any, err error) {
		t.Helper()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %#v, %v; want %#v", got, err, want)
		}
	}
	wantCode := func(err error, code ErrorCode) {
		t.Helper()
		if code == "" && err == nil {
			return
		}
		if e, ok := errors.AsType[*Error](err); !ok || e.Code != code {
			t.Fatalf("got %v, want %q", err, code)
		}
	}

	// Cross-language golden vectors (testdata/golden.json)
	var golden struct {
		Version       int
		CanonicalJSON []struct {
			Canonical, Digest string
			Input             json.RawMessage
		}
		Prompts []struct {
			TenantID, ProjectID, CompiledTemplate, RenderedText, ContentDigest, VariablesDigest string
			Source                                                                              PromptSourcePayload
			Snippets                                                                            map[string]SnippetSourcePayload
			Defaults, Runtime                                                                   map[string]any
			Placeholders                                                                        map[string][]RenderedMessage
			CompiledMessages                                                                    []ChatMessageTemplate
			RenderedMessages                                                                    []RenderedMessage
			SnippetURIs                                                                         []string
		}
	}
	f, err := os.Open("testdata/golden.json")
	eq(err, nil, nil)
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.UseNumber()
	eq(dec.Decode(&golden), nil, nil)
	eq(golden.Version, 1, nil)
	for _, v := range golden.CanonicalJSON {
		got, err := CanonicalJSON(v.Input)
		eq(string(got), v.Canonical, err)
		hash, err := SHA256Digest(v.Input)
		eq(hash, v.Digest, err)
	}
	for _, v := range golden.Prompts {
		parts := map[string]SnippetVersionPayload{}
		for a, s := range v.Snippets {
			part, err := CompileSnippet(s, "snippet commit")
			eq(part.ContentDigest, v.Source.Snippets[a].ContentDigest, err)
			parts[a] = part
		}
		p, err := CompilePrompt(v.Source, parts, CompileOptions{TenantID: v.TenantID, ProjectID: v.ProjectID})
		eq(p.ContentDigest, v.ContentDigest, err)
		want := RenderManifest{VariablesDigest: v.VariablesDigest, SnippetURIs: v.SnippetURIs}
		if p.PromptType == TypeText {
			got, m, err := RenderText(p, v.Defaults, v.Runtime)
			eq([3]any{got, m, p.CompiledTemplate}, [3]any{v.RenderedText, want, v.CompiledTemplate}, err)
		} else {
			got, m, err := RenderChat(p, v.Defaults, v.Runtime, v.Placeholders)
			eq([2]any{got, m}, [2]any{v.RenderedMessages, want}, err)
			eq(p.CompiledMessages, v.CompiledMessages, nil)
		}
	}

	// Compile, render & placeholder wire contract
	const uri = "artifact://tenant/projects/project/artifacts/prompt-snippet/art/versions/ver"
	s := PromptSourcePayload{
		SchemaVersion: PromptSchemaVersion, PromptType: TypeText, TemplateSyntax: TemplateSyntax,
		VariablesSchema: map[string]any{"type": "object"},
	}
	for _, tc := range [][2]any{
		{" \t", InvalidParameter},
		{"{{{x}}}", InvalidPromptSyntax},
		{"{{x}}", InvalidVariablesSchema},
		{"{{> missing}}", SnippetReferenceInvalid},
		{strings.Repeat("a", MaxCompiledBytes+1), PayloadTooLarge},
		{"{{> s}}", ErrorCode("")},
		{"{{> s}}{x}}", InvalidPromptSyntax},
	} {
		tmpl, code := tc[0].(string), tc[1].(ErrorCode)
		s.Body.Template, s.Snippets = tmpl, nil
		var parts map[string]SnippetVersionPayload
		if strings.Contains(tmpl, "{{> s}}") {
			c := map[bool]string{true: "static", false: "{"}[code == ""]
			ss := SnippetSourcePayload{SchemaVersion: SnippetSchemaVersion, Category: "static", Content: c}
			part, err := CompileSnippet(ss, "")
			wantCode(err, "")
			s.Snippets = map[string]SnippetRef{"s": {ArtifactURI: uri, ContentDigest: part.ContentDigest}}
			parts = map[string]SnippetVersionPayload{"s": part}
		}
		p, err := CompilePrompt(s, parts, CompileOptions{TenantID: "tenant", ProjectID: "project"})
		wantCode(err, code)
		if code == "" {
			got, m, err := RenderText(p, nil, nil)
			eq([2]any{got, m.SnippetURIs}, [2]any{"static", []string{uri}}, err)
		}
	}
	var m ChatMessageTemplate
	wire, err := json.Marshal(ChatMessageTemplate{Role: RolePlaceholder, Name: "x"})
	eq(string(wire), `{"role":"placeholder","name":"x","required":false}`, err)
	wantCode(json.Unmarshal([]byte(`{"role":"placeholder","name":"x"}`), &m), InvalidParameter)

	// Variables schema, binary64 & compatibility
	rules := func(rule string) map[string]any {
		var v map[string]any
		raw := `{"type":"object","additionalProperties":false,"properties":{"x":` + rule + `}}`
		d := json.NewDecoder(strings.NewReader(raw))
		d.UseNumber()
		wantCode(d.Decode(&v), "")
		return v
	}
	for _, r := range []string{
		`{"type":"array"}`, `{"type":"boolean","minimum":0}`, `{"type":"string","default":null}`,
		`{"type":"integer","enum":[3,3.0]}`, `{"type":"string","minLength":2,"default":"界"}`,
		`{"type":"array","items":{"type":"number"}}`, `{"type":"number","minimum":2,"maximum":1}`,
	} {
		wantCode(ValidateVariablesSchema(rules(r)), InvalidVariablesSchema)
	}
	vs := rules(`{"type":"integer","const":9007199254740993,"maximum":9007199254740992,"default":9007199254740992}`)
	val := map[string]any{"x": int64(9007199254740993)}
	gotV, err := MergeVariables(vs, nil, val)
	eq(gotV, val, err)
	_, err = MergeVariables(vs, nil, map[string]any{"x": json.Number("9007199254740992.01")})
	wantCode(err, InvalidPromptVariables)
	base := PromptVersionPayload{CompiledTemplate: "{{x}}"}
	base.PromptType, base.VariablesSchema = TypeText, rules(`{"type":"string","enum":["a","b"]}`)
	for _, tc := range [][2]string{
		{`{"type":"integer"}`, "VariableTypeChanged"},
		{`{"type":"string","const":"a"}`, "VariableConstraintTightened"},
		{`{"type":"string"}`, ""},
	} {
		tgt := base
		tgt.VariablesSchema = rules(tc[0])
		res := CheckCompatibility(base, tgt)
		eq(res.Compatible, tc[1] == "", nil)
		if tc[1] != "" {
			eq(res.BreakingChanges[0].Code, tc[1], nil)
		}
	}

	// Canonical JSON, URIs & secrets
	for bits, want := range map[uint64]string{
		0x8000000000000000: "0", 1: "5e-324", 0x7fefffffffffffff: "1.7976931348623157e+308",
		0x4340000000000000: "9007199254740992", 0x44b52d02c7e14af6: "1e+23", 0x3eb0c6f7a0b5ed8d: "0.000001",
	} {
		got, err := CanonicalJSON(math.Float64frombits(bits))
		eq(string(got), want, err)
	}
	for _, v := range []any{math.NaN(), math.Inf(1), json.Number("1e400"), json.Number("01"), "\xff", json.RawMessage(`"\ud800"`)} {
		if _, err := CanonicalJSON(v); err == nil {
			t.Errorf("accepted invalid JSON %v", v)
		}
	}
	const pURI = "artifact://tenant/projects/my%20project/artifacts/prompt/p/"
	u, err := ParseArtifactURI(pURI + "versions/v")
	eq(u.ProjectID, "my project", err)
	for _, suf := range []string{"versions/v", "aliases/staging", "aliases/preview", "aliases/production"} {
		wantCode(ValidateAgentPromptURI(pURI+suf), "")
	}
	for _, suf := range []string{"aliases/latest", "versions/", "versions/%ff", "versions/a%2Fb", "versions/v?"} {
		wantCode(ValidateAgentPromptURI(pURI+suf), InvalidParameter)
	}
	const sh = "artifact://tenant/artifacts/prompt-snippet/s/versions/v"
	wantCode(ValidateSnippetRefURI(sh, "tenant", "project", true), "")
	wantCode(ValidateSnippetRefURI(sh, "tenant", "project", false), SnippetReferenceInvalid)
	for _, sec := range []string{
		"-----BEGIN PRIVATE KEY-----", "ftk_" + strings.Repeat("a", 16), "sk-" + strings.Repeat("b", 25),
		"AKIA" + strings.Repeat("0", 16), "ghp_" + strings.Repeat("a", 36),
		"Authorization: Bearer " + strings.Repeat("a", 32), "Bearer eyJaaaaaaaaaa.bbbbbbbbbbbb.ccccccccccccccccccccc",
	} {
		err := ScanSecrets(sec)
		wantCode(err, SecretDetected)
		eq(strings.Contains(err.Error(), sec), false, nil)
	}
	wantCode(ScanSecrets("Authorization: Bearer <token>"), "")
	badSn := SnippetSourcePayload{
		SchemaVersion: SnippetSchemaVersion, Category: "c", Content: "sk-" + strings.Repeat("b", 25),
	}
	sv, err := CompileSnippet(badSn, "")
	wantCode(err, SecretDetected)
	eq(sv, SnippetVersionPayload{}, nil)
	s.Body.Template, s.Snippets = "ok", nil
	pv, err := CompilePrompt(s, nil, CompileOptions{CommitMessage: "ghp_" + strings.Repeat("a", 36)})
	wantCode(err, SecretDetected)
	eq(pv, PromptVersionPayload{}, nil)
}

func TestRenderBounded(t *testing.T) {
	p := PromptVersionPayload{
		PromptSourcePayload: PromptSourcePayload{
			SchemaVersion: PromptSchemaVersion, TemplateSyntax: TemplateSyntax, PromptType: TypeChat,
			VariablesSchema: map[string]any{"type": "object"},
		},
		CompiledMessages: []ChatMessageTemplate{
			{Role: RoleUser, Template: "{{x}}"},
			{Role: RolePlaceholder, Name: "history"},
			{Role: RoleAssistant, Template: "{{x}}!"},
		},
	}
	values := map[string]any{"x": []string{"a", "你"}}
	slots := map[string][]RenderedMessage{"history": {{Role: RoleUser, Content: "past"}}}
	size := len("usera\n你userpastassistanta\n你!")
	got, _, err := RenderBounded(p, nil, values, slots, size)
	if err != nil || len(got) != 3 || got[2].Content != "a\n你!" {
		t.Fatal(got, err)
	}
	for _, limit := range []int{size - 1, len("usera\n你userpas"), len("usera\n")} {
		out, _, err := RenderBounded(p, nil, values, slots, limit)
		if e, ok := errors.AsType[*Error](err); !ok || e.Code != PayloadTooLarge || out != nil {
			t.Fatal(limit, out, err)
		}
	}
}
