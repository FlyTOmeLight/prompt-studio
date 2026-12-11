package promptspec

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gowebpki/jcs"
)

var (
	identifierPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	placeholderPattern = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]{0,63})\s*$`)
)

func validIdentifier(name string) bool { return identifierPattern.MatchString(name) }

type tokenKind uint8

const (
	escapeToken tokenKind = iota
	variableToken
	snippetToken
)

type templateToken struct {
	kind       tokenKind
	start, end int
	name       string
}

// scanTemplate records only special tokens. The bytes between tokens are
// literal, including backslashes that are not directly followed by "{{".
func scanTemplate(source, path string) ([]templateToken, error) {
	if !utf8.ValidString(source) {
		return nil, specError(InvalidPromptSyntax, path, "template must be valid UTF-8")
	}
	var tokens []templateToken
	for pos := 0; pos < len(source); {
		next := strings.Index(source[pos:], "{{")
		if next < 0 {
			break
		}
		start := pos + next
		if start > pos && source[start-1] == '\\' {
			tokens = append(tokens, templateToken{kind: escapeToken, start: start - 1, end: start + 2})
			pos = start + 2
			continue
		}
		inside := source[start+2:]
		closeAt := strings.Index(inside, "}}")
		if closeAt < 0 {
			return nil, specError(InvalidPromptSyntax, path, "unclosed template expression")
		}
		expr := inside[:closeAt]
		kind := variableToken
		if snippet, ok := strings.CutPrefix(expr, ">"); ok {
			kind, expr = snippetToken, snippet
		}
		match := placeholderPattern.FindStringSubmatch(expr)
		if match == nil {
			return nil, specError(InvalidPromptSyntax, path, "invalid template expression")
		}
		pos = start + 2 + closeAt + 2
		tokens = append(tokens, templateToken{kind: kind, start: start, end: pos, name: match[1]})
	}
	return tokens, nil
}

func scanSnippet(content string) ([]templateToken, error) {
	tokens, err := scanTemplate(content, "content")
	if err != nil {
		return nil, err
	}
	for _, token := range tokens {
		if token.kind != escapeToken {
			return nil, specError(InvalidPromptSyntax, "content", "snippets may only contain static text")
		}
	}
	return tokens, nil
}

type literalSnippet struct {
	content string
	tokens  []templateToken
}

type templateCompiler struct {
	schema         *variableSchema
	snippets       map[string]literalSnippet
	usedVariables  map[string]bool
	usedSnippets   map[string]bool
	remainingBytes int
}

func (c *templateCompiler) expand(source, path string) (string, error) {
	tokens, err := scanTemplate(source, path)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	var expected []templateToken
	appendText := func(text string) error {
		if len(text) > c.remainingBytes {
			return specError(PayloadTooLarge, path, "compiled prompt exceeds 128 KiB")
		}
		c.remainingBytes -= len(text)
		out.WriteString(text)
		return nil
	}

	pos := 0
	for _, token := range tokens {
		if err := appendText(source[pos:token.start]); err != nil {
			return "", err
		}
		pos = token.end
		offset := out.Len()
		switch token.kind {
		case snippetToken:
			snippet, ok := c.snippets[token.name]
			if !ok {
				return "", specError(
					SnippetReferenceInvalid,
					path,
					"template references an undeclared snippet",
				)
			}
			c.usedSnippets[token.name] = true
			if err := appendText(snippet.content); err != nil {
				return "", err
			}
			for _, inserted := range snippet.tokens {
				inserted.start += offset
				inserted.end += offset
				expected = append(expected, inserted)
			}
		case variableToken, escapeToken:
			if token.kind == variableToken {
				if c.schema.properties[token.name] == nil {
					return "", specError(
						InvalidVariablesSchema,
						"variablesSchema.properties."+token.name,
						"template references an undeclared variable",
					)
				}
				c.usedVariables[token.name] = true
			}
			if err := appendText(source[token.start:token.end]); err != nil {
				return "", err
			}
			token.start, token.end = offset, out.Len()
			expected = append(expected, token)
		}
	}
	if err := appendText(source[pos:]); err != nil {
		return "", err
	}
	compiled := out.String()
	if len(c.snippets) != 0 {
		// Adjacent literal fragments can otherwise create a new "{{" or
		// escape a source expression where snippet and source bytes meet.
		actual, err := scanTemplate(compiled, path)
		if err != nil || !slices.Equal(actual, expected) {
			return "", specError(
				InvalidPromptSyntax,
				path,
				"snippet expansion changes the surrounding template syntax",
			)
		}
	}
	return compiled, nil
}

func renderTemplate(template, path string, values map[string]any) (string, error) {
	tokens, err := scanTemplate(template, path)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	pos := 0
	for _, token := range tokens {
		out.WriteString(template[pos:token.start])
		switch token.kind {
		case escapeToken:
			out.WriteString("{{")
		case snippetToken:
			return "", specError(
				InvalidPromptSyntax,
				path,
				"compiled template contains a snippet reference",
			)
		case variableToken:
			value, ok := values[token.name]
			if !ok || value == nil {
				return "", specError(
					InvalidPromptVariables,
					"variables."+token.name,
					"referenced variable is missing or null",
				)
			}
			out.WriteString(formatVariable(value))
		}
		pos = token.end
	}
	out.WriteString(template[pos:])
	return out.String(), nil
}

func formatVariable(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case []string, []any:
		list, _ := stringArray(value)
		return strings.Join(list, "\n")
	default:
		n, _ := numberOf(v)
		formatted, _ := jcs.NumberToJSON(n) // MergeVariables has already checked finiteness.
		return formatted
	}
}
