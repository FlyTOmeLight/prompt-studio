package middleware

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/server-go/constants"
	servermiddleware "github.com/FlyTOmeLight/server-go/middleware"
	core "github.com/FlyTOmeLight/server-go/pkg"
)

func TestTenantAuthorization(t *testing.T) {
	core.SetMode(core.TestMode)
	for _, tc := range []struct {
		name         string
		upstreamCode string
		code         string
		message      string
		upstream     int
		status       int
		bearer       bool
		path         string
	}{
		{name: "missing scope", path: "/unscoped", status: 400, code: "SCOPE_REQUIRED", message: "required scope is missing"},
		{name: "missing proof", status: 401, code: "AUTH_REQUIRED", message: "missing session cookie or bearer API key"},
		{name: "denied", bearer: true, upstream: 403, upstreamCode: "ACCESS_DENIED", status: 403, code: "ACCESS_DENIED", message: "upstream message"},
		{name: "scope not found", bearer: true, upstream: 404, upstreamCode: "SCOPE_NOT_FOUND", status: 404, code: "SCOPE_NOT_FOUND", message: "upstream message"},
		{name: "unavailable", bearer: true, upstream: 503, upstreamCode: "InternalError", status: 503, code: "IDENTITY_UNAVAILABLE"},
		{name: "verified scope", bearer: true, upstream: 200, status: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/internal/v1/scope/resolve" || tc.upstream == 0 {
					t.Errorf("unexpected scope resolution to %s", r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.upstream)
				if tc.upstream == http.StatusOK {
					_, _ = fmt.Fprint(
						w,
						`{"principal":{"id":"actor"},"user_id":"actor","tenant_id":"tenant","project_id":"project","ownership_state":"active"}`,
					)
					return
				}
				_ = json.NewEncoder(w).
					Encode(map[string]any{"error": ErrorResponse{Code: tc.upstreamCode, Message: "upstream message"}})
			}))
			defer upstream.Close()
			tenant, err := tenantv1.New(
				tenantv1.Config{Endpoint: upstream.URL, ServiceAPIKey: strings.Repeat("k", 32)},
			)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tenant.Close() })

			router := core.NewEngine()
			router.Use(servermiddleware.RequestID())
			auth := TenantAuthorization(tenantv1.AuthorizationConfig{Client: tenant, RequireTenant: true})
			next := func(c *core.Context) {
				if c.GetString(constants.KeyUserID) != "actor" ||
					c.GetString(constants.KeyTenantID) != "tenant" ||
					c.GetString(constants.KeyProjectID) != "project" {
					t.Errorf("verified identity was not published")
				}
				c.String(http.StatusOK, "authorized")
			}
			router.GET("/unscoped", auth, next)
			router.GET("/tenants/:tid/projects/:pid", auth, next)

			path := tc.path
			if path == "" {
				path = "/tenants/tenant/projects/project"
			}
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set(constants.HeaderRequestID, "request-123")
			if tc.bearer {
				req.Header.Set("Authorization", "Bearer user-key")
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, tc.status, recorder.Body)
			}
			if tc.status == http.StatusOK {
				if recorder.Body.String() != "authorized" {
					t.Fatalf("body = %s", recorder.Body)
				}
				return
			}
			var response ErrorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != tc.code || response.Message == "" ||
				(tc.message != "" && response.Message != tc.message) ||
				response.RequestID != "request-123" || strings.Contains(recorder.Body.String(), `"error"`) {
				t.Fatalf("unexpected error response: %s", recorder.Body)
			}
		})
	}
}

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
				RequireIdempotencyKey,
				func(c *core.Context) { c.Status(http.StatusNoContent) },
			)
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			for _, value := range tc.values {
				req.Header.Add(IdempotencyKeyHeader, value)
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, tc.status, recorder.Body)
			}
			if tc.status == http.StatusBadRequest {
				var response ErrorResponse
				if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				if response.Code != "InvalidParameter" || response.RequestID == "" {
					t.Fatalf("unexpected error response: %s", recorder.Body)
				}
			}
		})
	}
}

func TestAbortWithErrorIncludesDetails(t *testing.T) {
	core.SetMode(core.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := core.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	AbortWithError(ctx, http.StatusConflict, "RevisionConflict", "revision changed", map[string]any{"revision": 2})
	var response ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusConflict || response.Code != "RevisionConflict" ||
		response.RequestID == "" || response.Details["revision"] != float64(2) || !ctx.IsAborted() {
		t.Fatalf("unexpected error response: %s", recorder.Body)
	}
}

func TestDeriveRequestKey(t *testing.T) {
	key := DeriveRequestKey("user", "/v1/projects/a", "key")
	if raw, err := hex.DecodeString(key); err != nil || len(raw) != 32 {
		t.Fatalf("expected a 64-character hex digest, got %q", key)
	}
	if key != DeriveRequestKey("user", "/v1/projects/a", "key") {
		t.Fatal("same request produced a different key")
	}
	for _, other := range []string{
		DeriveRequestKey("other", "/v1/projects/a", "key"),
		DeriveRequestKey("user", "/v1/projects/b", "key"),
		DeriveRequestKey("user", "/v1/projects/a", "other"),
	} {
		if key == other {
			t.Fatalf("changed input produced the same key %q", key)
		}
	}
	if DeriveRequestKey("a", "b\x00c", "d") == DeriveRequestKey("a\x00b", "c", "d") {
		t.Fatal("field boundaries collided")
	}
}
