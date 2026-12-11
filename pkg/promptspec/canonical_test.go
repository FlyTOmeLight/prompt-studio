package promptspec

import (
	"encoding/json"
	"math"
	"strconv"
	"testing"
)

func TestCanonicalNumbersRFC8785(t *testing.T) {
	tests := []struct{ bits, want string }{
		{bits: "0000000000000000", want: "0"},
		{bits: "8000000000000000", want: "0"},
		{bits: "0000000000000001", want: "5e-324"},
		{bits: "8000000000000001", want: "-5e-324"},
		{bits: "7fefffffffffffff", want: "1.7976931348623157e+308"},
		{bits: "ffefffffffffffff", want: "-1.7976931348623157e+308"},
		{bits: "4340000000000000", want: "9007199254740992"},
		{bits: "c340000000000000", want: "-9007199254740992"},
		{bits: "4430000000000000", want: "295147905179352830000"},
		{bits: "44b52d02c7e14af5", want: "9.999999999999997e+22"},
		{bits: "44b52d02c7e14af6", want: "1e+23"},
		{bits: "44b52d02c7e14af7", want: "1.0000000000000001e+23"},
		{bits: "444b1ae4d6e2ef4e", want: "999999999999999700000"},
		{bits: "444b1ae4d6e2ef4f", want: "999999999999999900000"},
		{bits: "444b1ae4d6e2ef50", want: "1e+21"},
		{bits: "3eb0c6f7a0b5ed8c", want: "9.999999999999997e-7"},
		{bits: "3eb0c6f7a0b5ed8d", want: "0.000001"},
		{bits: "41b3de4355555553", want: "333333333.3333332"},
		{bits: "41b3de4355555554", want: "333333333.33333325"},
		{bits: "41b3de4355555555", want: "333333333.3333333"},
		{bits: "41b3de4355555556", want: "333333333.3333334"},
		{bits: "41b3de4355555557", want: "333333333.33333343"},
		{bits: "becbf647612f3696", want: "-0.0000033333333333333333"},
		{bits: "43143ff3c1cb0959", want: "1424953923781206.2"},
	}
	for _, tt := range tests {
		bits, err := strconv.ParseUint(tt.bits, 16, 64)
		if err != nil {
			t.Fatal(err)
		}
		got, err := CanonicalJSON(math.Float64frombits(bits))
		if err != nil || string(got) != tt.want {
			t.Errorf("bits %s: got %q, %v; want %q", tt.bits, got, err, tt.want)
		}
	}
}

func TestCanonicalJSONRejectsInvalidInputs(t *testing.T) {
	tests := []struct {
		name  string
		value any
	}{
		{name: "NaN", value: math.NaN()},
		{name: "infinity", value: math.Inf(1)},
		{name: "overflow", value: json.Number("1e400")},
		{name: "invalid_number", value: json.Number("01")},
		{name: "invalid_utf8", value: "\xff"},
		{name: "surrogate", value: json.RawMessage(`"\ud800"`)},
		{name: "duplicate_keys", value: json.RawMessage(`{"x":0,"\u0078":1}`)},
		{name: "invalid_raw", value: json.RawMessage(`[]{}`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if output, err := CanonicalJSON(tt.value); err == nil {
				t.Fatalf("canonicalized invalid JSON as %q", output)
			}
		})
	}
}

func TestContentDigestFieldBoundary(t *testing.T) {
	prompt, err := CompilePrompt(
		textSource("{{x}}", fields(map[string]any{"x": property("string")})),
		nil,
		CompileOptions{},
	)
	if err != nil {
		t.Fatal(err)
	}
	clone := prompt
	clone.CommitMessage = "different"
	clone.Body.Template = "different"
	clone.Snippets = map[string]SnippetRef{"unused": {ArtifactURI: "different"}}
	clone.RecommendedModel = map[string]any{"temperature": 0.8}
	got, err := PromptContentDigest(clone)
	if err != nil || got != prompt.ContentDigest {
		t.Fatalf("metadata changed digest: %s, %v", got, err)
	}
	clone.CompiledTemplate = "different"
	got, err = PromptContentDigest(clone)
	if err != nil || got == prompt.ContentDigest {
		t.Fatalf("compiled content did not change digest: %s, %v", got, err)
	}
	snippet := makeSnippet(t, "static")
	snippet.CommitMessage = "different"
	got, err = SnippetContentDigest(snippet)
	if err != nil || got != snippet.ContentDigest {
		t.Fatalf("commit message changed snippet digest: %s, %v", got, err)
	}
	snippet.Category = "different"
	got, err = SnippetContentDigest(snippet)
	if err != nil || got == snippet.ContentDigest {
		t.Fatalf("category did not change snippet digest: %s, %v", got, err)
	}
}
