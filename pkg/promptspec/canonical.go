package promptspec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// CanonicalJSON encodes a Go JSON value using RFC 8785. Raw JSON values (such
// as encoding/json.RawMessage) are checked for invalid Unicode and duplicate
// names. Numbers use the IEEE 754 binary64 domain.
func CanonicalJSON(v any) ([]byte, error) {
	raw, err := jsonv2.Marshal(v, jsonv2.FormatNilMapAsNull(true), jsonv2.FormatNilSliceAsNull(true))
	if err != nil {
		return nil, fmt.Errorf("canonical JSON: %w", err)
	}
	// Marshal has already checked I-JSON string and object-name validity.
	// Retain number literals until writing, so only one binary64 conversion
	// occurs and out-of-range values can be rejected.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("canonical JSON: %w", err)
	}
	out, err := appendCanonical(nil, value)
	if err != nil {
		return nil, fmt.Errorf("canonical JSON: %w", err)
	}
	return out, nil
}

func appendCanonical(dst []byte, value any) ([]byte, error) {
	switch value := value.(type) {
	case nil:
		return append(dst, "null"...), nil
	case bool:
		return strconv.AppendBool(dst, value), nil
	case string:
		return jsontext.AppendQuote(dst, value)
	case json.Number:
		f, err := value.Float64()
		if err != nil {
			return nil, err
		}
		return appendCanonicalNumber(dst, f), nil
	case []any:
		dst = append(dst, '[')
		for i, item := range value {
			if i > 0 {
				dst = append(dst, ',')
			}
			var err error
			dst, err = appendCanonical(dst, item)
			if err != nil {
				return nil, err
			}
		}
		return append(dst, ']'), nil
	case map[string]any:
		return appendCanonicalObject(dst, value)
	default:
		return nil, fmt.Errorf("unsupported decoded JSON type %T", value)
	}
}

type canonicalMember struct {
	name  string
	order []uint16
}

func appendCanonicalObject(dst []byte, object map[string]any) ([]byte, error) {
	members := make([]canonicalMember, 0, len(object))
	for name := range object {
		members = append(members, canonicalMember{name: name, order: utf16.Encode([]rune(name))})
	}
	slices.SortFunc(members, func(a, b canonicalMember) int { return slices.Compare(a.order, b.order) })
	dst = append(dst, '{')
	for i, field := range members {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst, _ = jsontext.AppendQuote(dst, field.name) // The decoder already validated Unicode.
		dst = append(dst, ':')
		var err error
		dst, err = appendCanonical(dst, object[field.name])
		if err != nil {
			return nil, err
		}
	}
	return append(dst, '}'), nil
}

func appendCanonicalNumber(dst []byte, n float64) []byte {
	if n == 0 {
		return append(dst, '0')
	}
	abs := math.Abs(n)
	if abs >= 1e-6 && abs < 1e21 {
		return strconv.AppendFloat(dst, n, 'f', -1, 64)
	}
	start := len(dst)
	dst = strconv.AppendFloat(dst, n, 'e', -1, 64)
	// strconv pads single-digit exponents while ECMAScript does not.
	if len(dst)-start >= 4 && dst[len(dst)-4] == 'e' && dst[len(dst)-2] == '0' {
		dst[len(dst)-2] = dst[len(dst)-1]
		dst = dst[:len(dst)-1]
	}
	return dst
}

func SHA256Digest(v any) (string, error) {
	data, err := CanonicalJSON(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func PromptContentDigest(p PromptVersionPayload) (string, error) {
	var output any
	if len(p.OutputSchema) != 0 {
		output = p.OutputSchema
	}
	content := map[string]any{
		"promptType":      p.PromptType,
		"variablesSchema": p.VariablesSchema,
		"outputSchema":    output,
	}
	switch p.PromptType {
	case TypeText:
		content["compiledTemplate"] = p.CompiledTemplate
	case TypeChat:
		content["compiledMessages"] = p.CompiledMessages
	default:
		return "", specError(InvalidParameter, "promptType", "expected text or chat")
	}
	return SHA256Digest(content)
}

func SnippetContentDigest(s SnippetVersionPayload) (string, error) {
	return SHA256Digest(map[string]string{"category": s.Category, "content": s.Content})
}

func VariablesDigest(variables map[string]any) (string, error) {
	if variables == nil {
		variables = map[string]any{}
	}
	return SHA256Digest(variables)
}

func validDigest(digest string) bool {
	raw, found := strings.CutPrefix(digest, "sha256:")
	if !found || len(raw) != sha256.Size*2 || strings.ToLower(raw) != raw {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}
