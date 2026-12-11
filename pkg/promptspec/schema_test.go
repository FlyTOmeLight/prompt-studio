package promptspec

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func TestVariablesSchemaValidation(t *testing.T) {
	tests := []struct {
		name    string
		raw     map[string]any
		invalid bool
	}{
		{name: "minimal", raw: map[string]any{"type": "object"}, invalid: false},
		{name: "nil", raw: nil, invalid: true},
		{name: "object_type", raw: map[string]any{"type": "string"}, invalid: true},
		{
			name:    "unknown_object_keyword",
			raw:     map[string]any{"type": "object", "patternProperties": map[string]any{}},
			invalid: true,
		},
		{
			name:    "required_undeclared",
			raw:     map[string]any{"type": "object", "required": []string{"x"}},
			invalid: true,
		},
		{
			name:    "required_duplicate",
			raw:     map[string]any{"type": "object", "required": []string{"x", "x"}},
			invalid: true,
		},
		{name: "required_wrong_type", raw: map[string]any{"type": "object", "required": "x"}, invalid: true},
		{
			name: "additional_schema",
			raw: map[string]any{
				"type":                 "object",
				"additionalProperties": map[string]any{"type": "string"},
			},
			invalid: true,
		},
		{
			name:    "properties_wrong_type",
			raw:     map[string]any{"type": "object", "properties": "x"},
			invalid: true,
		},
		{name: "bad_name", raw: fields(map[string]any{"bad.name": property("string")}), invalid: true},
		{
			name:    "unknown_property_keyword",
			raw:     fields(map[string]any{"x": map[string]any{"type": "string", "pattern": "a"}}),
			invalid: true,
		},
		{name: "object_property", raw: fields(map[string]any{"x": property("object")}), invalid: true},
		{name: "array_without_items", raw: fields(map[string]any{"x": property("array")}), invalid: true},
		{
			name: "array_nonstring_items",
			raw: fields(
				map[string]any{"x": map[string]any{"type": "array", "items": property("number")}},
			),
			invalid: true,
		},
		{
			name: "array_item_unknown_keyword",
			raw: fields(
				map[string]any{
					"x": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "string", "format": "email"},
					},
				},
			),
			invalid: true,
		},
		{
			name: "nonarray_items",
			raw: fields(
				map[string]any{"x": map[string]any{"type": "string", "items": property("string")}},
			),
			invalid: true,
		},
		{
			name:    "wrong_bound_keyword",
			raw:     fields(map[string]any{"x": map[string]any{"type": "boolean", "minimum": 0}}),
			invalid: true,
		},
		{
			name:    "negative_length",
			raw:     fields(map[string]any{"x": map[string]any{"type": "string", "minLength": -1}}),
			invalid: true,
		},
		{
			name: "fractional_length",
			raw: fields(
				map[string]any{"x": map[string]any{"type": "string", "minLength": json.Number("1.5")}},
			),
			invalid: true,
		},
		{
			name:    "nonfinite_bound",
			raw:     fields(map[string]any{"x": map[string]any{"type": "number", "maximum": math.Inf(1)}}),
			invalid: true,
		},
		{
			name: "inverted_bounds",
			raw: fields(
				map[string]any{"x": map[string]any{"type": "number", "minimum": 2, "maximum": 1}},
			),
			invalid: true,
		},
		{
			name:    "empty_enum",
			raw:     fields(map[string]any{"x": map[string]any{"type": "integer", "enum": []int{}}}),
			invalid: true,
		},
		{
			name: "duplicate_enum",
			raw: fields(
				map[string]any{
					"x": map[string]any{"type": "integer", "enum": []any{3, json.Number("3.0")}},
				},
			),
			invalid: true,
		},
		{
			name:    "invalid_const",
			raw:     fields(map[string]any{"x": map[string]any{"type": "integer", "const": "wrong"}}),
			invalid: true,
		},
		{
			name: "invalid_default",
			raw: fields(
				map[string]any{"x": map[string]any{"type": "string", "minLength": 2, "default": "界"}},
			),
			invalid: true,
		},
		{
			name: "invalid_enum_default",
			raw: fields(
				map[string]any{
					"x": map[string]any{
						"type":    "string",
						"enum":    []string{"allowed"},
						"default": "wrong",
					},
				},
			),
			invalid: true,
		},
		{
			name:    "null_default",
			raw:     fields(map[string]any{"x": map[string]any{"type": "string", "default": nil}}),
			invalid: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateVariablesSchema(tt.raw)
			if tt.invalid {
				wantCode(t, err, InvalidVariablesSchema)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMergeVariablesAndRenderTypes(t *testing.T) {
	schema := fields(map[string]any{
		"tier":  map[string]any{"type": "string", "enum": []string{"basic", "plus", "pro"}, "default": "basic"},
		"label": map[string]any{"type": "string", "minLength": 1, "maxLength": 2},
		"count": map[string]any{"type": "integer", "minimum": 1, "maximum": 3, "default": 1},
		"ratio": map[string]any{"type": "number", "minimum": -1, "maximum": 1, "default": json.Number("1e-7")},
		"flag":  map[string]any{"type": "boolean", "const": false, "default": false},
		"lines": map[string]any{
			"type": "array", "items": map[string]any{"type": "string", "minLength": 1},
			"minItems": 1, "maxItems": 2, "default": []any{"first", "second"},
		},
	})
	schema["required"] = []any{"label", "flag"}
	draft := textSource("{{tier}}|{{label}}|{{count}}|{{ratio}}|{{flag}}|{{lines}}", schema)
	p, err := CompilePrompt(draft, nil, CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defaults := map[string]any{"tier": "plus", "count": json.Number("2.0")}
	runtime := map[string]any{"tier": "pro", "label": "界🙂"}
	got, manifest, err := RenderText(p, defaults, runtime)
	if err != nil || got != "pro|界🙂|2|1e-7|false|first\nsecond" {
		t.Fatalf("render = %q, %v", got, err)
	}
	wantValues := map[string]any{
		"tier":  "pro",
		"label": "界🙂",
		"count": json.Number("2.0"),
		"ratio": json.Number("1e-7"),
		"flag":  false,
		"lines": []any{"first", "second"},
	}
	values, err := MergeVariables(schema, defaults, runtime)
	if err != nil || !reflect.DeepEqual(values, wantValues) ||
		!reflect.DeepEqual(defaults, map[string]any{"tier": "plus", "count": json.Number("2.0")}) {
		t.Fatalf("merged = %#v, defaults = %#v, error %v", values, defaults, err)
	}
	wantDigest, err := VariablesDigest(wantValues)
	if err != nil || manifest.VariablesDigest != wantDigest {
		t.Fatalf("manifest variables digest = %q, want %q, error %v", manifest.VariablesDigest, wantDigest, err)
	}
	for _, tt := range []struct {
		name  string
		value map[string]any
	}{
		{name: "missing_required", value: nil},
		{name: "unknown", value: map[string]any{"label": "ok", "extra": true}},
		{name: "const_rejects", value: map[string]any{"label": "ok", "flag": true}},
		{name: "enum_rejects", value: map[string]any{"label": "ok", "tier": "vip"}},
		{name: "rune_length", value: map[string]any{"label": "三文字"}},
		{name: "empty_string", value: map[string]any{"label": ""}},
		{name: "invalid_utf8", value: map[string]any{"label": "\xff"}},
		{name: "noninteger", value: map[string]any{"label": "ok", "count": 1.5}},
		{name: "fraction_rounds_to_integer", value: map[string]any{"label": "ok", "count": json.Number("1.00000000000000001")}},
		{name: "minimum", value: map[string]any{"label": "ok", "count": 0}},
		{name: "maximum", value: map[string]any{"label": "ok", "ratio": 2}},
		{name: "nonfinite", value: map[string]any{"label": "ok", "ratio": math.NaN()}},
		{name: "non_json_number", value: map[string]any{"label": "ok", "count": json.Number("0x1p0")}},
		{name: "too_few_items", value: map[string]any{"label": "ok", "lines": []string{}}},
		{name: "too_many_items", value: map[string]any{"label": "ok", "lines": []string{"a", "b", "c"}}},
		{name: "invalid_items", value: map[string]any{"label": "ok", "lines": []any{"a", true}}},
		{name: "item_constraint", value: map[string]any{"label": "ok", "lines": []string{""}}},
		{name: "null_array", value: map[string]any{"label": "ok", "lines": []string(nil)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := RenderText(p, defaults, tt.value)
			wantCode(t, err, InvalidPromptVariables)
		})
	}
	open := map[string]any{"type": "object", "additionalProperties": true}
	if _, err := MergeVariables(open, nil, map[string]any{"extra": []string{"ok"}}); err != nil {
		t.Fatal(err)
	}
	_, err = MergeVariables(open, nil, map[string]any{"extra": map[string]any{"nested": "unsupported"}})
	wantCode(t, err, InvalidPromptVariables)
}
