package promptspec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"strings"

	"github.com/gowebpki/jcs"
)

// CanonicalJSON encodes a Go JSON value using RFC 8785. Nil maps and slices
// encode as null. It rejects invalid Unicode, duplicate object names, and
// numbers outside the finite IEEE 754 binary64 range.
func CanonicalJSON(v any) ([]byte, error) {
	raw, err := jsonv2.Marshal(v, jsonv2.FormatNilMapAsNull(true), jsonv2.FormatNilSliceAsNull(true))
	if err != nil {
		return nil, fmt.Errorf("canonical JSON: %w", err)
	}
	// Marshaling checks the JSON syntax and Unicode. Check that number
	// literals, including those supplied as raw JSON, fit in binary64.
	if err := validateCanonicalNumbers(raw); err != nil {
		return nil, fmt.Errorf("canonical JSON: %w", err)
	}
	out, err := jcs.Transform(raw)
	if err != nil {
		return nil, fmt.Errorf("canonical JSON: %w", err)
	}
	return out, nil
}

func validateCanonicalNumbers(raw []byte) error {
	decoder := jsontext.NewDecoder(bytes.NewBuffer(raw))
	for {
		token, err := decoder.ReadToken()
		switch err {
		case io.EOF:
			return nil
		case nil:
		default:
			return err
		}
		if token.Kind() == jsontext.KindNumber {
			if _, err := token.Float(); err != nil {
				return err
			}
		}
	}
}

// SHA256Digest returns the SHA-256 of the RFC 8785 encoding as sha256: followed
// by 64 lowercase hexadecimal digits. It propagates CanonicalJSON errors.
func SHA256Digest(v any) (string, error) {
	data, err := CanonicalJSON(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// PromptContentDigest hashes the prompt type, compiled body, variables schema,
// and output schema. An empty output schema is treated as null. It returns
// InvalidParameter for an unsupported prompt type or a canonical encoding error
// for content that cannot be encoded.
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

// SnippetContentDigest hashes the category and content of a snippet, with the
// same encoding and error behavior as SHA256Digest.
func SnippetContentDigest(s SnippetVersionPayload) (string, error) {
	return SHA256Digest(map[string]string{"category": s.Category, "content": s.Content})
}

// VariablesDigest hashes the variable map and treats a nil map as an empty
// object. It propagates CanonicalJSON errors.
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
