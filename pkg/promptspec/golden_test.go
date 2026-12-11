package promptspec

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestCrossLanguageGolden(t *testing.T) {
	var golden struct {
		Version       int
		CanonicalJSON []struct {
			Name              string
			Input             json.RawMessage
			Canonical, Digest string
		}
		Prompts []struct {
			Name, TenantID, ProjectID      string
			Source                         PromptSourcePayload
			Snippets                       map[string]SnippetSourcePayload
			Defaults, Runtime              map[string]any
			Placeholders                   map[string][]RenderedMessage
			CompiledTemplate, RenderedText string
			CompiledMessages               []ChatMessageTemplate
			RenderedMessages               []RenderedMessage
			SnippetURIs                    []string
			ContentDigest, VariablesDigest string
		}
	}
	file, err := os.Open("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	dec := json.NewDecoder(file)
	dec.UseNumber()
	if err := dec.Decode(&golden); err != nil {
		t.Fatal(err)
	}
	if golden.Version != 1 || len(golden.CanonicalJSON) == 0 || len(golden.Prompts) == 0 {
		t.Fatal("missing v1 golden inputs")
	}
	for _, vector := range golden.CanonicalJSON {
		t.Run(vector.Name, func(t *testing.T) {
			got, err := CanonicalJSON(vector.Input)
			if err != nil || string(got) != vector.Canonical {
				t.Fatalf("canonical = %q, %v; want %q", got, err, vector.Canonical)
			}
			digest, err := SHA256Digest(vector.Input)
			if err != nil || digest != vector.Digest {
				t.Fatalf("digest = %s, %v; want %s", digest, err, vector.Digest)
			}
		})
	}
	for _, vector := range golden.Prompts {
		t.Run(vector.Name, func(t *testing.T) {
			resolved := make(map[string]SnippetVersionPayload)
			for alias, source := range vector.Snippets {
				snippet, err := CompileSnippet(source, "a commit message not in the digest")
				if err != nil {
					t.Fatal(err)
				}
				if want := vector.Source.Snippets[alias].ContentDigest; snippet.ContentDigest != want {
					t.Fatalf("snippet %s digest = %s; want %s", alias, snippet.ContentDigest, want)
				}
				resolved[alias] = snippet
			}
			version, err := CompilePrompt(vector.Source, resolved, CompileOptions{
				TenantID:      vector.TenantID,
				ProjectID:     vector.ProjectID,
				CommitMessage: "a different message",
			})
			if err != nil {
				t.Fatal(err)
			}
			if version.ContentDigest != vector.ContentDigest {
				t.Fatalf("content digest = %s; want %s", version.ContentDigest, vector.ContentDigest)
			}
			var manifest RenderManifest
			switch version.PromptType {
			case TypeText:
				if version.CompiledTemplate != vector.CompiledTemplate {
					t.Fatalf(
						"compiled = %q; want %q",
						version.CompiledTemplate,
						vector.CompiledTemplate,
					)
				}
				got, info, err := RenderText(version, vector.Defaults, vector.Runtime)
				if err != nil || got != vector.RenderedText {
					t.Fatalf("rendered = %q, %v; want %q", got, err, vector.RenderedText)
				}
				manifest = info
			case TypeChat:
				if !reflect.DeepEqual(version.CompiledMessages, vector.CompiledMessages) {
					t.Fatalf(
						"compiled = %#v; want %#v",
						version.CompiledMessages,
						vector.CompiledMessages,
					)
				}
				got, info, err := RenderChat(
					version,
					vector.Defaults,
					vector.Runtime,
					vector.Placeholders,
				)
				if err != nil || !reflect.DeepEqual(got, vector.RenderedMessages) {
					t.Fatalf("rendered = %#v, %v; want %#v", got, err, vector.RenderedMessages)
				}
				manifest = info
			default:
				t.Fatalf("unsupported golden type %q", version.PromptType)
			}
			want := RenderManifest{VariablesDigest: vector.VariablesDigest, SnippetURIs: vector.SnippetURIs}
			if !reflect.DeepEqual(manifest, want) {
				t.Fatalf("manifest = %#v; want %#v", manifest, want)
			}
		})
	}
}
