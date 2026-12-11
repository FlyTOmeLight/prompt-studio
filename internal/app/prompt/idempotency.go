package prompt

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"unicode/utf8"

	core "github.com/FlyTOmeLight/server-go/pkg"
)

const idempotencyKeyHeader = "Idempotency-Key"

// idempotencyKey is evaluated after authorization and before any business work.
func idempotencyKey(c *core.Context) (string, error) {
	values := c.Request.Header.Values(idempotencyKeyHeader)
	if len(values) != 1 || strings.TrimSpace(values[0]) == "" ||
		!utf8.ValidString(values[0]) || utf8.RuneCountInString(values[0]) > 64 {
		return "", invalid("Idempotency-Key must contain 1 to 64 characters")
	}
	return values[0], nil
}

// deriveRequestKey hashes the exact actor, concrete request path, and validated
// key. Length prefixes keep the field boundaries unambiguous.
func deriveRequestKey(actorID, path, idempotencyKey string) string {
	var input []byte
	for _, value := range []string{actorID, path, idempotencyKey} {
		input = binary.AppendUvarint(input, uint64(len(value)))
		input = append(input, value...)
	}
	digest := sha256.Sum256(input)
	return hex.EncodeToString(digest[:])
}
