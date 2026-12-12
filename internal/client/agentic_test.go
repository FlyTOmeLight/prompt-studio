package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FlyTOmeLight/server-go/constants"

	pv1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func TestAgenticBoundaries(t *testing.T) {
	for _, cfg := range []AgenticConfig{
		{Endpoint: "https://user@example.test"},
		{Endpoint: "https://example.test?query"},
		{Endpoint: "https://example.test", Timeout: -time.Second},
		{Endpoint: "https://example.test", ServiceAPIKey: "bad\nkey"},
	} {
		if _, err := NewAgentic(cfg); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
	if c, err := NewAgentic(AgenticConfig{}); c != nil || err != nil {
		t.Fatal("disabled agentic kit", err)
	}
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(constants.HeaderImpersonateProjectID) != "" ||
			r.Header.Get(constants.HeaderProjectID) != "" {
			t.Error("tenant scope must omit project headers")
		}
		switch r.URL.Path {
		case "/internal/v1/metrics/prompts":
			if r.Header.Get("Authorization") != "Bearer service" ||
				r.Header.Get(constants.HeaderImpersonateTenantID) != "tenant" ||
				r.Header.Get(constants.HeaderImpersonateUserID) != "user" {
				t.Error("missing tenant identity")
			}
			switch r.URL.Query().Get("artifactID") {
			case "empty":
				_, _ = w.Write([]byte(`{"items":[]}`))
			case "other":
				_, _ = w.Write([]byte(`{"items":[{"artifactID":"foreign"}]}`))
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		case "/v1/agents/redirect/rollout":
			http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
		case "/v1/agents/mismatch/rollout":
			_, _ = w.Write([]byte(`{"agent":{"id":"mismatch","rolloutRevision":3}}`))
		case "/v1/agents/slow/rollout":
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		default:
			t.Error("unexpected request or credential-bearing redirect")
		}
	}))
	defer peer.Close()
	c, err := NewAgentic(AgenticConfig{Endpoint: peer.URL + "/", ServiceAPIKey: "service"})
	if err != nil {
		t.Fatal(err)
	}
	items, api := c.GetPromptMetrics(t.Context(), "tenant", "", "user", "", MetricsQuery{ArtifactID: "empty"})
	if api != nil || items == nil || len(items) != 0 {
		t.Fatal(items, api)
	}
	for _, id := range []string{"other", "missing", ""} {
		if _, api := c.GetPromptMetrics(
			t.Context(),
			"tenant",
			"",
			"user",
			"",
			MetricsQuery{ArtifactID: id},
		); api == nil ||
			api.Code != pv1.CodeAgenticKitUnavailable {
			t.Fatal("invalid metrics response accepted", id, api)
		}
	}
	for _, id := range []string{"redirect", "mismatch", "slow"} {
		if id == "slow" {
			c.http.Timeout = 25 * time.Millisecond
		}
		if _, api := c.UpdateAgentRollout(
			t.Context(),
			"Bearer owner",
			"tenant",
			"",
			"",
			id,
			RolloutUpdate{},
		); api == nil || api.Status != 503 ||
			api.Code != pv1.CodeAgenticKitUnavailable {
			t.Fatal("unexpected rollout outcome", id, api)
		}
	}
}

func TestAgenticUnauthorized(t *testing.T) {
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "sensitive upstream detail", http.StatusUnauthorized)
	}))
	defer peer.Close()
	c, err := NewAgentic(AgenticConfig{Endpoint: peer.URL, ServiceAPIKey: "service"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	_, metrics := c.GetPromptMetrics(ctx, "tenant", "", "user", "", MetricsQuery{ArtifactID: "asset"})
	if metrics == nil || metrics.Status != 503 || metrics.Code != pv1.CodeAgenticKitUnavailable ||
		metrics.Message != "Agentic Kit unavailable" {
		t.Fatal("service key rejection should be sanitized and reported as unavailable")
	}
	_, update := c.UpdateAgentRollout(ctx, "Bearer owner", "tenant", "", "", "agent", RolloutUpdate{})
	if update == nil || update.Status != 401 || update.Code != pv1.CodeAccessDenied ||
		update.Message != "Agentic Kit access denied" {
		t.Fatal("owner token rejection should be sanitized and remain unauthorized")
	}
}

func TestAgenticRolloutDefaults(t *testing.T) {
	for _, tc := range []struct {
		name     string
		defaults *map[string]any
		want     string
	}{
		{name: "inherit", defaults: nil, want: ""},
		{name: "clear", defaults: &map[string]any{}, want: "{}"},
		{name: "replace", defaults: &map[string]any{"k": "v"}, want: `{"k":"v"}`},
		{name: "large integer", defaults: &map[string]any{"n": json.Number("9007199254740993")}, want: `{"n":9007199254740993}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || r.URL.Path != "/v1/agents/a/rollout" ||
					r.Header.Get("Authorization") != "Bearer owner" ||
					r.Header.Get("Content-Type") != "application/json" {
					t.Error("expected authenticated rollout PUT")
				}
				var body struct {
					Override map[string]json.RawMessage `json:"promptOverride"`
				}
				if json.NewDecoder(r.Body).Decode(&body) != nil ||
					string(body.Override["artifactURI"]) != `"uri"` ||
					string(body.Override["defaults"]) != tc.want {
					t.Error("unexpected prompt override encoding")
				}
				_, _ = w.Write([]byte(`{"agent":{"id":"a","rolloutRevision":1}}`))
			}))
			defer peer.Close()
			c, err := NewAgentic(AgenticConfig{Endpoint: peer.URL})
			if err != nil {
				t.Fatal(err)
			}
			in := RolloutUpdate{
				CreateCanaryFromPublished: true,
				PromptOverride: &AgenticPromptSpec{
					ArtifactURI: "uri",
					Defaults:    tc.defaults,
				},
			}
			if _, api := c.UpdateAgentRollout(
				t.Context(),
				"Bearer owner",
				"tenant",
				"",
				"",
				"a",
				in,
			); api != nil {
				t.Fatal(api)
			}
		})
	}
}
