package promptspec

import "testing"

func TestCompatibilityInputChanges(t *testing.T) {
	stringRule := property("string")
	optional := map[string]any{"type": "string", "default": "new"}
	one := func(rule map[string]any) map[string]any { return fields(map[string]any{"x": rule}) }
	base := PromptVersionPayload{
		PromptSourcePayload: textSource("{{x}}", one(stringRule)),
		CompiledTemplate:    "{{x}}",
	}
	withY := func(rule map[string]any, required bool) PromptVersionPayload {
		p := base
		p.CompiledTemplate = "{{x}}{{y}}"
		p.VariablesSchema = fields(map[string]any{"x": stringRule, "y": rule})
		if required {
			p.VariablesSchema["required"] = []string{"y"}
		}
		return p
	}
	ruleChange := func(before, after map[string]any) (PromptVersionPayload, PromptVersionPayload) {
		old, target := base, base
		old.VariablesSchema, target.VariablesSchema = one(before), one(after)
		return old, target
	}
	enumOld, enumNew := ruleChange(
		map[string]any{"type": "string", "enum": []string{"a", "b"}},
		map[string]any{"type": "string", "enum": []string{"a"}},
	)
	constOld, constNew := ruleChange(stringRule, map[string]any{"type": "string", "const": "a"})
	lengthOld, lengthNew := ruleChange(stringRule, map[string]any{"type": "string", "minLength": 1, "maxLength": 2})
	numberOld, numberNew := ruleChange(
		property("number"),
		map[string]any{"type": "number", "minimum": 0, "maximum": 2},
	)
	array := func(items map[string]any) map[string]any { return map[string]any{"type": "array", "items": items} }
	arrOld, arrNew := ruleChange(
		array(stringRule),
		map[string]any{"type": "array", "items": stringRule, "minItems": 1, "maxItems": 2},
	)
	itemOld, itemNew := ruleChange(array(stringRule), array(map[string]any{"type": "string", "minLength": 1}))
	sameValuesOld, sameValuesNew := ruleChange(
		map[string]any{"type": "string", "enum": []string{"a"}},
		map[string]any{"type": "string", "const": "a", "minLength": 1},
	)
	open, closed := base, base
	open.VariablesSchema = map[string]any{"type": "object", "properties": map[string]any{"x": stringRule}}
	invalid := base
	invalid.VariablesSchema = one(map[string]any{"type": "string", "pattern": "x"})
	changedType := base
	changedType.VariablesSchema = one(property("integer"))
	changedPromptType := PromptVersionPayload{
		PromptSourcePayload: chatSource(nil, base.VariablesSchema),
		CompiledMessages:    []ChatMessageTemplate{{Role: RoleSystem, Template: "{{x}}"}},
	}
	escaped := withY(stringRule, false)
	escaped.CompiledTemplate = `{{x}}\{{y}}`
	for _, tt := range []struct {
		name            string
		current, target PromptVersionPayload
		code            string
	}{
		{name: "no_change", current: base, target: base, code: ""},
		{name: "optional_with_default", current: base, target: withY(optional, false), code: ""},
		{name: "optional_not_referenced", current: base, target: escaped, code: ""},
		{name: "rollback_removes_property", current: withY(optional, false), target: base, code: "VariableRemoved"},
		{name: "required_with_default", current: base, target: withY(optional, true), code: "RequiredVariableAdded"},
		{name: "optional_but_referenced", current: base, target: withY(stringRule, false), code: "TemplateVariableRequired"},
		{name: "removed_default", current: withY(optional, false), target: withY(stringRule, false), code: "TemplateVariableRequired"},
		{name: "type", current: base, target: changedType, code: "VariableTypeChanged"},
		{name: "prompt_type", current: base, target: changedPromptType, code: "PromptTypeChanged"},
		{name: "enum", current: enumOld, target: enumNew, code: "VariableConstraintTightened"},
		{name: "enum_widening", current: enumNew, target: enumOld, code: ""},
		{name: "const", current: constOld, target: constNew, code: "VariableConstraintTightened"},
		{name: "length", current: lengthOld, target: lengthNew, code: "VariableConstraintTightened"},
		{name: "number", current: numberOld, target: numberNew, code: "VariableConstraintTightened"},
		{name: "items", current: arrOld, target: arrNew, code: "VariableConstraintTightened"},
		{name: "items_string_constraint", current: itemOld, target: itemNew, code: "VariableConstraintTightened"},
		{name: "additional_properties", current: open, target: closed, code: "AdditionalPropertiesDisallowed"},
		{name: "equivalent_constraint", current: sameValuesOld, target: sameValuesNew, code: ""},
		{name: "invalid_target_schema", current: base, target: invalid, code: string(InvalidVariablesSchema)},
		{name: "invalid_current_schema", current: invalid, target: base, code: string(InvalidVariablesSchema)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := CheckCompatibility(tt.current, tt.target)
			if tt.code == "" {
				if !got.Compatible || len(got.BreakingChanges) != 0 {
					t.Fatalf("should be compatible: %#v", got)
				}
			} else if got.Compatible || !hasIssue(got.BreakingChanges, tt.code) {
				t.Fatalf("expected %s: %#v", tt.code, got)
			}
		})
	}
}

func TestCompatibilityChatChanges(t *testing.T) {
	before := PromptVersionPayload{
		PromptSourcePayload: chatSource(nil, noFields()),
		CompiledMessages:    []ChatMessageTemplate{{Role: RoleSystem, Template: "hi"}},
	}
	before.OutputSchema = map[string]any{
		"type":       "object",
		"properties": map[string]any{"answer": property("string")},
	}
	after := before
	after.OutputSchema = map[string]any{
		"type":       "object",
		"properties": map[string]any{"category": property("string")},
		"required":   []string{"category"},
	}
	after.CompiledMessages = []ChatMessageTemplate{
		before.CompiledMessages[0],
		{Role: RolePlaceholder, Name: "history"},
	}
	result := CheckCompatibility(before, after)
	if !result.Compatible || !hasIssue(result.Warnings, "OutputSchemaChanged") {
		t.Fatalf("got %#v", result)
	}
	rollback := CheckCompatibility(after, before)
	if rollback.Compatible || !hasIssue(rollback.BreakingChanges, "PlaceholderRemoved") {
		t.Fatalf("rollback got %#v", rollback)
	}
	required := after
	required.CompiledMessages = []ChatMessageTemplate{
		before.CompiledMessages[0],
		{Role: RolePlaceholder, Name: "history", Required: true},
	}
	for _, current := range []PromptVersionPayload{before, after} {
		result := CheckCompatibility(current, required)
		if result.Compatible || !hasIssue(result.BreakingChanges, "RequiredPlaceholderAdded") {
			t.Fatalf("required placeholder got %#v", result)
		}
	}
}

func hasIssue(issues []CompatibilityIssue, code string) bool {
	for _, issue := range issues {
		if issue.Code == code {
			return true
		}
	}
	return false
}
