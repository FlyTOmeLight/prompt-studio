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

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

type variableSchema struct {
	compiled   *jsonschema.Schema
	properties map[string]*variableRule
	required   map[string]bool
	additional bool
}

type variableRule struct {
	compiled     *jsonschema.Schema
	kind         string
	items        *variableRule
	defaultValue any
	hasDefault   bool
	enum         []any
	constant     any
	hasConst     bool
	bounds       map[string]*float64
}

var jsonNumberPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// ValidateVariablesSchema checks the supported JSON Schema subset for prompt
// variables, including defaults on array items. Invalid schemas return
// InvalidVariablesSchema with the path to the offending keyword or rule.
func ValidateVariablesSchema(raw map[string]any) error {
	_, err := parseVariablesSchema(raw)
	return err
}

func parseVariablesSchema(raw map[string]any) (*variableSchema, error) {
	const path = "variablesSchema"
	if objectType, _ := raw["type"].(string); objectType != "object" {
		return nil, specError(InvalidVariablesSchema, path+".type", "expected object")
	}
	schema := &variableSchema{
		properties: make(map[string]*variableRule),
		required:   make(map[string]bool),
		additional: true,
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	properties := make(map[string]any)
	document := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": variableValueSchema,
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
				rule, err := parseVariableRule(compiler, fields[name], fieldPath, false)
				if err != nil {
					return nil, err
				}
				schema.properties[name] = rule
				properties[name] = rule.reference()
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
			document["required"] = jsonStrings(names)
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
			if !additional {
				document["additionalProperties"] = false
			}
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
	compiled, err := compileSchema(compiler, document, path)
	if err != nil {
		return nil, err
	}
	schema.compiled = compiled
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

// variableValueSchema constrains additional properties to renderable values.
var variableValueSchema = map[string]any{
	"type":  []any{"string", "number", "boolean", "array"},
	"items": map[string]any{"type": "string"},
}

// The type-only schemas check enum and const declarations independently of
// the rule's other restrictions, which may intentionally exclude a candidate.
var variableTypes = func() map[string]*jsonschema.Schema {
	const resource = "https://promptspec.invalid/variable-types"
	defs := map[string]any{
		"string":  map[string]any{"type": "string"},
		"integer": map[string]any{"type": "integer"},
		"number":  map[string]any{"type": "number"},
		"boolean": map[string]any{"type": "boolean"},
		"array":   map[string]any{"type": "array", "items": variableValueSchema["items"]},
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(resource, map[string]any{"$defs": defs}); err != nil {
		panic(err)
	}
	types := make(map[string]*jsonschema.Schema, len(defs))
	for name := range defs {
		types[name] = compiler.MustCompile(resource + "#/$defs/" + name)
	}
	return types
}()

func compileSchema(compiler *jsonschema.Compiler, document map[string]any, path string) (*jsonschema.Schema, error) {
	resource := "https://promptspec.invalid/" + path
	if err := compiler.AddResource(resource, document); err != nil {
		return nil, specError(InvalidVariablesSchema, path, "cannot load the variable schema")
	}
	schema, err := compiler.Compile(resource)
	if err != nil {
		return nil, specError(InvalidVariablesSchema, path, "cannot compile the variable schema")
	}
	return schema, nil
}

func (r *variableRule) reference() map[string]any {
	return map[string]any{"$ref": r.compiled.Location}
}

func parseVariableRule(compiler *jsonschema.Compiler, raw any, path string, item bool) (*variableRule, error) {
	fields, ok := raw.(map[string]any)
	if !ok {
		return nil, specError(InvalidVariablesSchema, path, "expected an object")
	}
	kind, _ := fields["type"].(string)
	valueType := variableTypes[kind]
	if valueType == nil {
		return nil, specError(InvalidVariablesSchema, path+".type", "unsupported variable type")
	}
	if item && kind != "string" {
		return nil, specError(InvalidVariablesSchema, path+".type", "array items must be strings")
	}
	rule := &variableRule{kind: kind, bounds: make(map[string]*float64)}
	document := map[string]any{"type": kind}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		value := fields[key]
		keywordPath := path + "." + key
		switch key {
		case "type":
		case "items":
			if kind != "array" {
				return nil, specError(InvalidVariablesSchema, keywordPath, "items requires type array")
			}
			items, err := parseVariableRule(compiler, value, keywordPath, true)
			if err != nil {
				return nil, err
			}
			rule.items = items
			document[key] = items.reference()
		case "default":
			rule.defaultValue, rule.hasDefault = value, true
		case "enum":
			values, err := parseVariableEnum(value, kind, keywordPath)
			if err != nil {
				return nil, err
			}
			rule.enum = values
			document[key] = values
		case "const":
			rule.constant, rule.hasConst = value, true
		case "minLength", "maxLength", "minimum", "maximum", "minItems", "maxItems":
			bound, err := rule.parseBound(key, value, keywordPath)
			if err != nil {
				return nil, err
			}
			document[key] = bound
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
	for _, pair := range [][2]string{
		{"minLength", "maxLength"}, {"minimum", "maximum"}, {"minItems", "maxItems"},
	} {
		minBound, maxBound := rule.bounds[pair[0]], rule.bounds[pair[1]]
		if minBound != nil && maxBound != nil && *minBound > *maxBound {
			return nil, specError(InvalidVariablesSchema, path, "minimum exceeds maximum")
		}
	}
	if rule.hasConst {
		constant := schemaValue(rule.constant, kind)
		if valueType.Validate(constant) != nil {
			return nil, specError(
				InvalidVariablesSchema,
				path+".const",
				"expected a value of the declared type",
			)
		}
		document["const"] = constant
	}
	compiled, err := compileSchema(compiler, document, path)
	if err != nil {
		return nil, err
	}
	rule.compiled = compiled
	if rule.hasDefault && !rule.accepts(rule.defaultValue) {
		return nil, specError(InvalidVariablesSchema, path+".default", "default violates the variable schema")
	}
	return rule, nil
}

func parseVariableEnum(raw any, kind, path string) ([]any, error) {
	values, ok := schemaArray(raw)
	if !ok || len(values) == 0 {
		return nil, specError(InvalidVariablesSchema, path, "expected a nonempty array")
	}
	seen := make(map[string]bool, len(values))
	for i, candidate := range values {
		normalized := schemaValue(candidate, kind)
		if variableTypes[kind].Validate(normalized) != nil {
			return nil, specError(InvalidVariablesSchema, path, "expected values of the declared type")
		}
		key, err := CanonicalJSON(normalized)
		if err != nil {
			return nil, specError(
				InvalidVariablesSchema,
				path,
				"enum value cannot be encoded as canonical JSON",
			)
		}
		if seen[string(key)] {
			return nil, specError(InvalidVariablesSchema, path, "enum values must be unique")
		}
		seen[string(key)] = true
		values[i] = normalized
	}
	return values, nil
}

func (r *variableRule) accepts(value any) bool {
	// Compatibility checks use the same rule as runtime validation.
	return r.compiled.Validate(schemaValue(value, r.kind)) == nil
}

func (r *variableRule) parseBound(key string, value any, path string) (any, error) {
	n, ok := numberOf(value)
	if !ok {
		return nil, specError(InvalidVariablesSchema, path, "expected a finite number")
	}
	if key == "minimum" || key == "maximum" {
		if r.kind != "number" && r.kind != "integer" {
			return nil, specError(InvalidVariablesSchema, path, "numeric bound requires number or integer")
		}
		r.bounds[key] = &n
		return n, nil
	}
	if n < 0 || variableTypes["integer"].Validate(schemaValue(value, "integer")) != nil {
		return nil, specError(InvalidVariablesSchema, path, "expected a nonnegative integer")
	}
	switch key {
	case "minLength", "maxLength":
		if r.kind != "string" {
			return nil, specError(InvalidVariablesSchema, path, "length bound requires string")
		}
	case "minItems", "maxItems":
		if r.kind != "array" {
			return nil, specError(InvalidVariablesSchema, path, "item bound requires array")
		}
	}
	r.bounds[key] = &n
	// The validator stores counts as int. Larger bounds exceed any possible
	// Go array or string length.
	if n >= float64(math.MaxInt) {
		return math.MaxInt, nil
	}
	return n, nil
}

// schemaValue adapts Go values to the types expected by jsonschema. Nil
// represents an unsupported value since the variable schema disallows null.
func schemaValue(value any, kind string) any {
	switch value := value.(type) {
	case string:
		if utf8.ValidString(value) {
			return value
		}
	case bool:
		return value
	case []string, []any:
		if values, ok := stringArray(value); ok {
			return jsonStrings(values)
		}
	default:
		number, ok := numberOf(value)
		if !ok {
			return nil
		}
		// Compare numbers in the same binary64 domain as their digest. For
		// integers, first reject a JSON decimal that only rounds to an integer.
		if literal, ok := value.(json.Number); ok && kind == "integer" {
			if number == 0 {
				mantissa := string(literal)
				if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
					mantissa = mantissa[:i]
				}
				if strings.Trim(mantissa, "-0.") != "" {
					return nil
				}
			} else if variableTypes["integer"].Validate(literal) != nil {
				return nil
			}
		}
		return number
	}
	return nil
}

func jsonStrings(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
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

// MergeVariables validates the variables schema, then overlays schema defaults,
// caller defaults, and runtime values in that order. It returns a new map
// containing the original Go values and reports InvalidVariablesSchema or
// InvalidPromptVariables on validation failure.
func MergeVariables(raw, defaults, runtime map[string]any) (map[string]any, error) {
	schema, err := parseVariablesSchema(raw)
	if err != nil {
		return nil, err
	}
	values := make(map[string]any)
	for name, rule := range schema.properties {
		if rule.hasDefault {
			values[name] = rule.defaultValue
		}
	}
	maps.Copy(values, defaults)
	maps.Copy(values, runtime)
	instance := make(map[string]any, len(values))
	for name, value := range values {
		var kind string
		if rule := schema.properties[name]; rule != nil {
			kind = rule.kind
		}
		instance[name] = schemaValue(value, kind)
	}
	if err := schema.compiled.Validate(instance); err != nil {
		return nil, schema.mergeError(err.(*jsonschema.ValidationError))
	}
	return values, nil
}

func (s *variableSchema) mergeError(err *jsonschema.ValidationError) *Error {
	// The library visits properties in map order. Report the first invalid
	// supplied variable by name, then the first missing required variable.
	var invalidName string
	var hasInvalid bool
	record := func(name string) {
		if !hasInvalid || name < invalidName {
			invalidName, hasInvalid = name, true
		}
	}
	var missing []string
	var collect func(*jsonschema.ValidationError)
	collect = func(problem *jsonschema.ValidationError) {
		if len(problem.Causes) != 0 {
			for _, cause := range problem.Causes {
				collect(cause)
			}
			return
		}
		switch problemKind := problem.ErrorKind.(type) {
		case *kind.Required:
			missing = problemKind.Missing
		case *kind.AdditionalProperties:
			for _, name := range problemKind.Properties {
				record(name)
			}
		default:
			record(problem.InstanceLocation[0])
		}
	}
	collect(err)
	switch {
	case !hasInvalid:
		return specError(
			InvalidPromptVariables,
			"variables."+slices.Min(missing),
			"required variable is missing",
		)
	case s.properties[invalidName] != nil:
		return specError(InvalidPromptVariables, "variables."+invalidName, "value violates the variable schema")
	case s.additional:
		return specError(InvalidPromptVariables, "variables", "unsupported variable value")
	default:
		return specError(InvalidPromptVariables, "variables", "additional variables are not allowed")
	}
}
