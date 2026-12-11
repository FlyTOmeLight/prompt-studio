package promptspec

import (
	"bytes"
	"maps"
	"slices"
)

// CompatibilityIssue describes a breaking change or an advisory finding.
type CompatibilityIssue struct {
	// Code identifies the type of change.
	Code string `json:"code"`

	// Path locates the affected field.
	Path string `json:"path"`

	// Message describes the effect of the change.
	Message string `json:"message"`
}

// CompatibilityResult describes whether callers can use the target version.
type CompatibilityResult struct {
	// Compatible is true when the comparison found no breaking changes.
	Compatible bool `json:"compatible"`

	// BreakingChanges contains changes that prevent callers from using the target.
	BreakingChanges []CompatibilityIssue `json:"breakingChanges"`

	// Warnings contains changes callers may need to review before switching.
	Warnings []CompatibilityIssue `json:"warnings"`
}

// CheckCompatibility checks current callers against the target version. A
// rollback supplies the live version as current and the older one as target.
func CheckCompatibility(current, target PromptVersionPayload) CompatibilityResult {
	result := CompatibilityResult{BreakingChanges: []CompatibilityIssue{}, Warnings: []CompatibilityIssue{}}
	if current.PromptType != target.PromptType {
		result.add("PromptTypeChanged", "promptType", "prompt type changed")
	}
	oldSchema := compatibilitySchema(&result, current, "current")
	newSchema := compatibilitySchema(&result, target, "target")
	oldRefs, oldPlaceholders := compatibilityTemplate(&result, current, oldSchema, "current")
	newRefs, newPlaceholders := compatibilityTemplate(&result, target, newSchema, "target")
	if oldSchema != nil && newSchema != nil {
		compareSchemas(&result, oldSchema, newSchema, oldRefs, newRefs)
	}
	if current.PromptType == TypeChat && target.PromptType == TypeChat {
		for _, name := range slices.Sorted(maps.Keys(oldPlaceholders)) {
			if _, ok := newPlaceholders[name]; !ok {
				result.add(
					"PlaceholderRemoved",
					"compiledMessages."+name,
					"existing placeholder was removed",
				)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(newPlaceholders)) {
			if newPlaceholders[name] && !oldPlaceholders[name] {
				result.add(
					"RequiredPlaceholderAdded",
					"compiledMessages."+name,
					"target requires a placeholder callers could omit",
				)
			}
		}
		oldOutput, oldErr := CanonicalJSON(nonemptySchema(current.OutputSchema))
		newOutput, newErr := CanonicalJSON(nonemptySchema(target.OutputSchema))
		switch {
		case oldErr != nil || newErr != nil:
			result.add("InvalidOutputSchema", "outputSchema", "output schema is not valid JSON")
		case !bytes.Equal(oldOutput, newOutput):
			result.Warnings = append(result.Warnings, CompatibilityIssue{
				Code:    "OutputSchemaChanged",
				Path:    "outputSchema",
				Message: "review consumers of the structured output",
			})
		}
	}
	result.Compatible = len(result.BreakingChanges) == 0
	return result
}

func nonemptySchema(schema map[string]any) map[string]any {
	if len(schema) == 0 {
		return nil
	}
	return schema
}

func (r *CompatibilityResult) add(code, path, message string) {
	r.BreakingChanges = append(r.BreakingChanges, CompatibilityIssue{Code: code, Path: path, Message: message})
}

func compatibilitySchema(result *CompatibilityResult, p PromptVersionPayload, side string) *variableSchema {
	schema, err := parseVariablesSchema(p.VariablesSchema)
	if err != nil {
		result.add(string(InvalidVariablesSchema), side+".variablesSchema", err.Error())
	}
	return schema
}

func compatibilityTemplate(
	result *CompatibilityResult,
	p PromptVersionPayload,
	schema *variableSchema,
	side string,
) (map[string]bool, map[string]bool) {
	refs, placeholders := make(map[string]bool), make(map[string]bool)
	if err := validatePromptShape(
		p.PromptType,
		p.CompiledTemplate,
		side+".compiledTemplate",
		p.CompiledMessages,
		p.OutputSchema,
	); err != nil {
		result.add(string(InvalidParameter), side, err.Error())
		return refs, placeholders
	}
	scan := func(text, path string) {
		tokens, err := scanTemplate(text, path)
		if err != nil {
			result.add(string(InvalidPromptSyntax), path, err.Error())
			return
		}
		for _, token := range tokens {
			switch token.kind {
			case variableToken:
				refs[token.name] = true
				if schema != nil && schema.properties[token.name] == nil {
					result.add(
						string(InvalidVariablesSchema),
						path,
						"template references an undeclared variable",
					)
				}
			case snippetToken:
				result.add(
					string(InvalidPromptSyntax),
					path,
					"compiled template contains a snippet reference",
				)
			}
		}
	}
	if p.PromptType == TypeText {
		scan(p.CompiledTemplate, side+".compiledTemplate")
	}
	for _, message := range p.CompiledMessages {
		if message.Role == RolePlaceholder {
			placeholders[message.Name] = message.Required
		} else {
			scan(message.Template, side+".compiledMessages")
		}
	}
	return refs, placeholders
}

func compareSchemas(
	result *CompatibilityResult,
	current, target *variableSchema,
	currentRefs, targetRefs map[string]bool,
) {
	if current.additional && !target.additional {
		result.add(
			"AdditionalPropertiesDisallowed",
			"variablesSchema.additionalProperties",
			"target rejects previously accepted additional variables",
		)
	}
	for _, name := range slices.Sorted(maps.Keys(target.properties)) {
		rule := target.properties[name]
		old := current.properties[name]
		path := "variablesSchema.properties." + name
		switch {
		case target.required[name] && !current.required[name]:
			result.add("RequiredVariableAdded", path, "target makes this variable required")
		case targetRefs[name] && !target.required[name] && !rule.hasDefault &&
			(old == nil || (!currentRefs[name] && !current.required[name]) || old.hasDefault):
			result.add(
				"TemplateVariableRequired",
				path,
				"the target template needs this variable and has no default",
			)
		case old != nil && old.hasDefault && !rule.hasDefault && target.required[name]:
			result.add(
				"VariableDefaultRemoved",
				path,
				"callers previously could rely on a default for this required variable",
			)
		}
		if old == nil {
			continue
		}
		switch {
		case old.kind != rule.kind:
			result.add("VariableTypeChanged", path, "variable type changed")
		case ruleTightened(old, rule):
			result.add("VariableConstraintTightened", path, "target rejects a previously valid value")
		}
	}
	if !target.additional {
		for _, name := range slices.Sorted(maps.Keys(current.properties)) {
			if target.properties[name] == nil {
				result.add(
					"VariableRemoved",
					"variablesSchema.properties."+name,
					"target rejects this previously declared variable",
				)
			}
		}
	}
}

func ruleTightened(old, target *variableRule) bool {
	switch {
	case old.hasConst:
		return old.accepts(old.constant) && !target.accepts(old.constant)
	case old.enum != nil:
		for _, candidate := range old.enum {
			if old.accepts(candidate) && !target.accepts(candidate) {
				return true
			}
		}
		return false
	case old.kind == "boolean":
		return !target.accepts(true) || !target.accepts(false)
	case target.hasConst || target.enum != nil:
		return true
	}
	switch old.kind {
	case "string":
		return rangeTightened(
			old.bounds["minLength"],
			old.bounds["maxLength"],
			target.bounds["minLength"],
			target.bounds["maxLength"],
			0,
		)
	case "number", "integer":
		oldMin, oldMax := old.bounds["minimum"], old.bounds["maximum"]
		newMin, newMax := target.bounds["minimum"], target.bounds["maximum"]
		return (newMin != nil && (oldMin == nil || *newMin > *oldMin)) ||
			(newMax != nil && (oldMax == nil || *newMax < *oldMax))
	case "array":
		oldMax := old.bounds["maxItems"]
		return rangeTightened(
			old.bounds["minItems"],
			oldMax,
			target.bounds["minItems"],
			target.bounds["maxItems"],
			0,
		) ||
			(oldMax == nil || *oldMax > 0) && ruleTightened(old.items, target.items)
	}
	return false
}

func rangeTightened(oldMin, oldMax, newMin, newMax *float64, defaultMin float64) bool {
	minimum := defaultMin
	if oldMin != nil {
		minimum = *oldMin
	}
	return (newMin != nil && *newMin > minimum) ||
		(newMax != nil && (oldMax == nil || *newMax < *oldMax))
}
