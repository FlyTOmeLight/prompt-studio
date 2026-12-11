package promptspec

import (
	"encoding/json"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type variableSchema struct {
	properties map[string]*variableRule
	required   map[string]bool
	additional bool
}

type variableRule struct {
	kind                 string
	items                *variableRule
	defaultValue         any
	hasDefault           bool
	enum                 map[string]any
	constant             any
	hasConst             bool
	minLength, maxLength *float64
	minimum, maximum     *float64
	minItems, maxItems   *float64
}

var jsonNumberPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// ValidateVariablesSchema checks the supported object schema and its defaults.
func ValidateVariablesSchema(raw map[string]any) error {
	_, err := parseVariablesSchema(raw)
	return err
}

func parseVariablesSchema(raw map[string]any) (*variableSchema, error) {
	const path = "variablesSchema"
	if raw["type"] != "object" {
		return nil, specError(InvalidVariablesSchema, path+".type", "expected object")
	}
	schema := &variableSchema{
		properties: make(map[string]*variableRule),
		required:   make(map[string]bool),
		additional: true,
	}
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		switch key {
		case "type":
		case "properties":
			fields, ok := schemaProperties(raw[key])
			if !ok || fields == nil {
				return nil, specError(InvalidVariablesSchema, path+".properties", "expected an object")
			}
			for _, name := range slices.Sorted(maps.Keys(fields)) {
				fieldPath := path + ".properties." + name
				if !validIdentifier(name) {
					return nil, specError(
						InvalidVariablesSchema,
						path+".properties",
						"invalid variable name",
					)
				}
				rule, err := parseVariableRule(fields[name], fieldPath, false)
				if err != nil {
					return nil, err
				}
				schema.properties[name] = rule
			}
		case "required":
			names, ok := stringArray(raw[key])
			if !ok {
				return nil, specError(
					InvalidVariablesSchema,
					path+".required",
					"expected an array of variable names",
				)
			}
			for _, name := range names {
				if schema.required[name] {
					return nil, specError(
						InvalidVariablesSchema,
						path+".required",
						"duplicate variable name",
					)
				}
				schema.required[name] = true
			}
		case "additionalProperties":
			additional, ok := raw[key].(bool)
			if !ok {
				return nil, specError(
					InvalidVariablesSchema,
					path+".additionalProperties",
					"expected a boolean",
				)
			}
			schema.additional = additional
		default:
			return nil, specError(InvalidVariablesSchema, path, "unsupported object schema keyword")
		}
	}
	for name := range schema.required {
		if schema.properties[name] == nil {
			return nil, specError(
				InvalidVariablesSchema,
				path+".required",
				"required variables must be declared in properties",
			)
		}
	}
	return schema, nil
}

func schemaProperties(raw any) (map[string]any, bool) {
	switch raw := raw.(type) {
	case map[string]any:
		return raw, true
	case map[string]map[string]any:
		if raw == nil {
			return nil, false
		}
		properties := make(map[string]any, len(raw))
		for k, v := range raw {
			properties[k] = v
		}
		return properties, true
	default:
		return nil, false
	}
}

func parseVariableRule(raw any, path string, item bool) (*variableRule, error) {
	fields, ok := raw.(map[string]any)
	if !ok {
		return nil, specError(InvalidVariablesSchema, path, "expected an object")
	}
	kind, _ := fields["type"].(string)
	switch kind {
	case "string", "integer", "number", "boolean", "array":
	default:
		return nil, specError(InvalidVariablesSchema, path+".type", "unsupported variable type")
	}
	if item && kind != "string" {
		return nil, specError(InvalidVariablesSchema, path+".type", "array items must be strings")
	}
	rule := &variableRule{kind: kind}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		value := fields[key]
		keywordPath := path + "." + key
		switch key {
		case "type":
		case "items":
			if kind != "array" {
				return nil, specError(InvalidVariablesSchema, keywordPath, "items requires type array")
			}
			var err error
			rule.items, err = parseVariableRule(value, keywordPath, true)
			if err != nil {
				return nil, err
			}
		case "default":
			rule.defaultValue, rule.hasDefault = value, true
		case "enum":
			values, ok := schemaArray(value)
			if !ok || len(values) == 0 {
				return nil, specError(InvalidVariablesSchema, keywordPath, "expected a nonempty array")
			}
			rule.enum = make(map[string]any, len(values))
			for _, candidate := range values {
				if !rule.matchesType(candidate) {
					return nil, specError(
						InvalidVariablesSchema,
						keywordPath,
						"expected values of the declared type",
					)
				}
				k := variableKey(candidate)
				if _, duplicate := rule.enum[k]; duplicate {
					return nil, specError(
						InvalidVariablesSchema,
						keywordPath,
						"enum values must be unique",
					)
				}
				rule.enum[k] = candidate
			}
		case "const":
			rule.constant, rule.hasConst = value, true
		case "minLength", "maxLength", "minimum", "maximum", "minItems", "maxItems":
			if err := rule.parseBound(key, value, keywordPath); err != nil {
				return nil, err
			}
		default:
			return nil, specError(InvalidVariablesSchema, path, "unsupported variable schema keyword")
		}
	}
	if kind == "array" && rule.items == nil {
		return nil, specError(
			InvalidVariablesSchema,
			path+".items",
			"array variables must declare string items",
		)
	}
	for _, pair := range [][2]*float64{
		{rule.minLength, rule.maxLength}, {rule.minimum, rule.maximum}, {rule.minItems, rule.maxItems},
	} {
		if pair[0] != nil && pair[1] != nil && *pair[0] > *pair[1] {
			return nil, specError(InvalidVariablesSchema, path, "minimum exceeds maximum")
		}
	}
	if rule.hasConst && !rule.matchesType(rule.constant) {
		return nil, specError(InvalidVariablesSchema, path+".const", "expected a value of the declared type")
	}
	if rule.hasDefault && !rule.accepts(rule.defaultValue) {
		return nil, specError(InvalidVariablesSchema, path+".default", "default violates the variable schema")
	}
	return rule, nil
}

func (r *variableRule) parseBound(key string, value any, path string) error {
	n, ok := numberOf(value)
	if !ok {
		return specError(InvalidVariablesSchema, path, "expected a finite number")
	}
	switch key {
	case "minimum", "maximum":
		if r.kind != "number" && r.kind != "integer" {
			return specError(InvalidVariablesSchema, path, "numeric bound requires number or integer")
		}
		if key == "minimum" {
			r.minimum = &n
		} else {
			r.maximum = &n
		}
	default:
		if n < 0 || !isInteger(value, n) {
			return specError(InvalidVariablesSchema, path, "expected a nonnegative integer")
		}
		switch key {
		case "minLength", "maxLength":
			if r.kind != "string" {
				return specError(InvalidVariablesSchema, path, "length bound requires string")
			}
			if key == "minLength" {
				r.minLength = &n
			} else {
				r.maxLength = &n
			}
		case "minItems", "maxItems":
			if r.kind != "array" {
				return specError(InvalidVariablesSchema, path, "item bound requires array")
			}
			if key == "minItems" {
				r.minItems = &n
			} else {
				r.maxItems = &n
			}
		}
	}
	return nil
}

func (r *variableRule) matchesType(value any) bool {
	switch r.kind {
	case "string":
		s, ok := value.(string)
		return ok && utf8.ValidString(s)
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "array":
		_, ok := stringArray(value)
		return ok
	case "number", "integer":
		n, ok := numberOf(value)
		return ok && (r.kind == "number" || isInteger(value, n))
	}
	return false
}

func (r *variableRule) accepts(value any) bool {
	if !r.matchesType(value) {
		return false
	}
	if r.hasConst || r.enum != nil {
		key := variableKey(value)
		if r.hasConst && key != variableKey(r.constant) {
			return false
		}
		if _, ok := r.enum[key]; r.enum != nil && !ok {
			return false
		}
	}
	switch r.kind {
	case "string":
		return within(float64(utf8.RuneCountInString(value.(string))), r.minLength, r.maxLength)
	case "number", "integer":
		n, _ := numberOf(value)
		return within(n, r.minimum, r.maximum)
	case "array":
		values, _ := stringArray(value)
		if !within(float64(len(values)), r.minItems, r.maxItems) {
			return false
		}
		for _, item := range values {
			if !r.items.accepts(item) {
				return false
			}
		}
	}
	return true
}

func within(value float64, min, max *float64) bool {
	return (min == nil || value >= *min) && (max == nil || value <= *max)
}

// variableKey compares values in the same JSON number domain as their digest.
// Callers validate the type before constructing a key.
func variableKey(value any) string {
	switch value := value.(type) {
	case string:
		return "s:" + value
	case bool:
		return strconv.FormatBool(value)
	case []string, []any:
		list, _ := stringArray(value)
		data, _ := json.Marshal(list)
		return string(data)
	default:
		n, _ := numberOf(value)
		return string(appendCanonicalNumber(nil, n))
	}
}

func isInteger(value any, number float64) bool {
	n, ok := value.(json.Number)
	if !ok {
		return math.Trunc(number) == number
	}
	// A JSON decimal can round to a whole binary64 number. Test the literal
	// for integrality so an explicitly fractional input still fails.
	s := strings.TrimPrefix(string(n), "-")
	expAt := strings.IndexAny(s, "eE")
	exp := 0
	if expAt >= 0 {
		var err error
		exp, err = strconv.Atoi(s[expAt+1:])
		if err != nil {
			// A nonzero mantissa with an unrepresentably large positive
			// exponent has already failed the finite number check.
			exp = -len(s)
		}
		s = s[:expAt]
	}
	whole, fraction, _ := strings.Cut(s, ".")
	digits := whole + fraction
	nonzero := strings.TrimRight(digits, "0")
	return nonzero == "" || exp >= len(fraction)-(len(digits)-len(nonzero))
}

func numberOf(value any) (float64, bool) {
	if n, ok := value.(json.Number); ok {
		if !jsonNumberPattern.MatchString(string(n)) {
			return 0, false
		}
		f, err := n.Float64()
		return f, err == nil
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return float64(rv.Uint()), true
	case reflect.Float64:
		f := rv.Float()
		return f, !math.IsInf(f, 0) && !math.IsNaN(f)
	case reflect.Float32:
		f := rv.Float()
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return 0, false
		}
		// Preserve the JSON representation of a native float32.
		f, _ = strconv.ParseFloat(strconv.FormatFloat(f, 'g', -1, 32), 64)
		return f, true
	}
	return 0, false
}

func schemaArray(value any) ([]any, bool) {
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Array && (rv.Kind() != reflect.Slice || rv.IsNil()) {
		return nil, false
	}
	out := make([]any, rv.Len())
	for i := range out {
		out[i] = rv.Index(i).Interface()
	}
	return out, true
}

func stringArray(value any) ([]string, bool) {
	switch values := value.(type) {
	case []string:
		if values == nil {
			return nil, false
		}
		for _, s := range values {
			if !utf8.ValidString(s) {
				return nil, false
			}
		}
		return values, true
	case []any:
		if values == nil {
			return nil, false
		}
		out := make([]string, 0, len(values))
		for _, item := range values {
			s, ok := item.(string)
			if !ok || !utf8.ValidString(s) {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

func supportedVariable(value any) bool {
	switch value := value.(type) {
	case string:
		return utf8.ValidString(value)
	case bool:
		return true
	case []string, []any:
		_, ok := stringArray(value)
		return ok
	default:
		_, ok := numberOf(value)
		return ok
	}
}

// MergeVariables applies defaults in precedence order and validates the result.
func MergeVariables(raw, defaults, runtime map[string]any) (map[string]any, error) {
	schema, err := parseVariablesSchema(raw)
	if err != nil {
		return nil, err
	}
	return schema.merge(defaults, runtime)
}

func (s *variableSchema) merge(defaults, runtime map[string]any) (map[string]any, error) {
	values := make(map[string]any)
	for name, rule := range s.properties {
		if rule.hasDefault {
			values[name] = rule.defaultValue
		}
	}
	maps.Copy(values, defaults)
	maps.Copy(values, runtime)
	for _, name := range slices.Sorted(maps.Keys(values)) {
		rule, declared := s.properties[name]
		if !declared && !s.additional {
			return nil, specError(
				InvalidPromptVariables,
				"variables",
				"additional variables are not allowed",
			)
		}
		if !declared && !supportedVariable(values[name]) {
			return nil, specError(InvalidPromptVariables, "variables", "unsupported variable value")
		}
		if declared && !rule.accepts(values[name]) {
			return nil, specError(
				InvalidPromptVariables,
				"variables."+name,
				"value violates the variable schema",
			)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.required)) {
		if _, ok := values[name]; !ok {
			return nil, specError(InvalidPromptVariables, "variables."+name, "required variable is missing")
		}
	}
	return values, nil
}
