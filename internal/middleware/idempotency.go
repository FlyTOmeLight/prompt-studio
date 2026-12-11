package middleware

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"strings"
	"unicode/utf8"

	core "github.com/FlyTOmeLight/server-go/pkg"
)

const IdempotencyKeyHeader = "Idempotency-Key"

// RequireIdempotencyKey validates a mutation's key after the route authorizes the caller.
func RequireIdempotencyKey(c *core.Context) {
	values := c.Request.Header.Values(IdempotencyKeyHeader)
	if len(values) != 1 || strings.TrimSpace(values[0]) == "" ||
		!utf8.ValidString(values[0]) || utf8.RuneCountInString(values[0]) > 64 {
		AbortWithError(
			c,
			http.StatusBadRequest,
			"InvalidParameter",
			"Idempotency-Key must contain 1 to 64 characters",
			nil,
		)
		return
	}
	c.Next()
}

// DeriveRequestKey hashes the exact actor, concrete request path, and validated
// key. Length prefixes keep the field boundaries unambiguous.
func DeriveRequestKey(actorID, path, idempotencyKey string) string {
	var input []byte
	for _, value := range []string{actorID, path, idempotencyKey} {
		input = binary.AppendUvarint(input, uint64(len(value)))
		input = append(input, value...)
	}
	digest := sha256.Sum256(input)
	return hex.EncodeToString(digest[:])
}
