package prompt

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	core "github.com/FlyTOmeLight/server-go/pkg"

	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func TestRequireIdempotencyKey(t *testing.T) {
	core.SetMode(core.TestMode)
	for _, tc := range []struct {
		name   string
		values []string
		status int
	}{
		{name: "absent", status: 400},
		{name: "empty", values: []string{""}, status: 400},
		{name: "whitespace", values: []string{" \t "}, status: 400},
		{name: "duplicate", values: []string{"first", "second"}, status: 400},
		{name: "shortest", values: []string{"a"}, status: 204},
		{name: "longest Unicode", values: []string{strings.Repeat("片", 64)}, status: 204},
		{name: "too long", values: []string{strings.Repeat("a", 65)}, status: 400},
		{name: "invalid UTF-8", values: []string{"\xff"}, status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := core.NewEngine()
			router.POST(
				"/",
				func(c *core.Context) {
					if _, err := idempotencyKey(c); err != nil {
						abortError(c, err)
						return
					}
					c.Status(http.StatusNoContent)
				},
			)
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			for _, value := range tc.values {
				req.Header.Add(promptv1.HeaderIdempotencyKey, value)
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, tc.status, recorder.Body)
			}
			if tc.status == http.StatusBadRequest {
				var response testErrorResponse
				if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				if response.Code != promptv1.CodeInvalidParameter || response.RequestID == "" {
					t.Fatalf("unexpected error response: %s", recorder.Body)
				}
			}
		})
	}
}

func TestDeriveRequestKey(t *testing.T) {
	key := deriveRequestKey("user", "/v1/projects/a", "key")
	if raw, err := hex.DecodeString(key); err != nil || len(raw) != 32 {
		t.Fatalf("expected a 64-character hex digest, got %q", key)
	}
	if key != deriveRequestKey("user", "/v1/projects/a", "key") {
		t.Fatal("same request produced a different key")
	}
	for _, other := range []string{
		deriveRequestKey("other", "/v1/projects/a", "key"),
		deriveRequestKey("user", "/v1/projects/b", "key"),
		deriveRequestKey("user", "/v1/projects/a", "other"),
	} {
		if key == other {
			t.Fatalf("changed input produced the same key %q", key)
		}
	}
	if deriveRequestKey("a", "b\x00c", "d") == deriveRequestKey("a\x00b", "c", "d") {
		t.Fatal("field boundaries collided")
	}
}
