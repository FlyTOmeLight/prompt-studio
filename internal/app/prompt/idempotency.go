package prompt

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"net/url"
	"strings"
	"unicode/utf8"

	core "github.com/FlyTOmeLight/server-go/pkg"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

// idempotencyKey is evaluated after authorization and before any business work.
func idempotencyKey(c *core.Context) (string, error) {
	values := c.Request.Header.Values(promptv1.HeaderIdempotencyKey)
	if len(values) != 1 || strings.TrimSpace(values[0]) == "" ||
		!utf8.ValidString(values[0]) || utf8.RuneCountInString(values[0]) > 64 {
		return "", invalid(promptv1.HeaderIdempotencyKey + " must contain 1 to 64 characters")
	}
	return values[0], nil
}

// scopedRequestKey keeps project replays compatible with keys created before
// scope selection moved from the URL to headers.
func scopedRequestKey(identity client.ArtifactIdentity, path, key string) string {
	scope := "/v1/tenants/" + url.PathEscape(identity.TenantID)
	if identity.ProjectID != "" {
		scope += "/projects/" + url.PathEscape(identity.ProjectID)
	}
	return deriveRequestKey(identity.ActorID, scope+strings.TrimPrefix(path, "/v1"), key)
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
