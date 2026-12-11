package promptv1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/constants"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

func testPayload(t *testing.T, template string) promptspec.PromptVersionPayload {
	t.Helper()
	p, err := promptspec.CompilePrompt(promptspec.PromptSourcePayload{
		SchemaVersion:  promptspec.PromptSchemaVersion,
		PromptType:     promptspec.TypeText,
		TemplateSyntax: promptspec.TemplateSyntax,
		Body:           promptspec.PromptBody{Template: template},
		VariablesSchema: map[string]any{
			"type":     "object",
			"required": []string{"name"},
			"properties": map[string]any{
				"name": map[string]any{"type": "string"},
			},
		},
	}, nil, promptspec.CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func testVersion(req ResolveRequest, number int64, payload promptspec.PromptVersionPayload) ProjectVersion {
	id := "ver_" + strconv.FormatInt(number, 10)
	return ProjectVersion{
		AssetID:   req.AssetID,
		Kind:      AssetKindPrompt,
		VersionID: id,
		Number:    number,
		VersionURI: fmt.Sprintf(
			"artifact://%s/projects/%s/artifacts/prompt/artifact/versions/%s",
			req.TenantID,
			req.ProjectID,
			id,
		),
		PromptPayload: &payload,
	}
}

func newTestClient(t *testing.T, config ClientConfig) *Client {
	t.Helper()
	c, err := NewClient(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func waitSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for request")
	}
}

func expectResolution(
	t *testing.T,
	c *Client,
	req ResolveRequest,
	n int64,
	hit bool,
	opts ...ResolveOption,
) *ResolveResponse {
	t.Helper()
	got, err := c.Resolve(t.Context(), req, opts...)
	if err != nil || got.Number != n || got.CacheHit != hit {
		t.Fatalf("Resolve() = %+v, %v, want number %d (cache hit %t)", got, err, n, hit)
	}
	return got
}

func TestResolveCacheAndSWR(t *testing.T) {
	p := testPayload(t, "Hi {{name}}")
	ref := ResolveRequest{TenantID: "tn", ProjectID: "p", AssetID: "asset", Alias: AliasProduction}
	var aliasCalls, numberCalls atomic.Int64
	var version atomic.Int64
	version.Store(1)
	var blocking, unavailable atomic.Bool
	entered, resume := make(chan struct{}, 1), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/sdk/v1/prompts/asset/resolve" ||
			r.Header.Get(
				constants.HeaderTenantID,
			) != "tn" || r.Header.Get(constants.HeaderProjectID) != "p" ||
			r.Header.Get(constants.HeaderAuthorization) != "Bearer ftk_example" {
			t.Errorf("wrong SDK request %s %s", r.Method, r.URL)
		}
		n := version.Load()
		if alias := r.URL.Query().Get("alias"); alias != "" {
			if alias != string(AliasProduction) {
				t.Errorf("unexpected alias %s", alias)
			}
			aliasCalls.Add(1)
			if blocking.Load() {
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-resume:
				case <-r.Context().Done():
					return
				}
			}
			if unavailable.Load() {
				w.WriteHeader(503)
				return
			}
		} else {
			numberCalls.Add(1)
			n, _ = strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
		}
		_ = json.NewEncoder(w).Encode(testVersion(ref, n, p))
	}))
	t.Cleanup(server.Close)
	c := newTestClient(t, ClientConfig{Endpoint: server.URL + "/sdk/", APIKey: "ftk_example", CacheCapacity: 2})
	if c.ttl != time.Minute {
		t.Fatalf("CacheTTL was %v", c.ttl)
	}
	expire := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		value, ok := c.aliases.Get(ref)
		if !ok {
			t.Fatal("alias missing")
		}
		value.expires = time.Now().Add(-time.Second)
		c.aliases.Add(ref, value)
	}
	currentRefresh := func() chan struct{} {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.refreshing[ref]
	}
	finishRefresh := func(refresh <-chan struct{}) {
		t.Helper()
		if refresh == nil {
			t.Fatal("background refresh is missing")
		}
		select {
		case resume <- struct{}{}:
		case <-time.After(time.Second):
			t.Fatal("refresh stopped waiting for the peer")
		}
		waitSignal(t, refresh)
	}

	first := expectResolution(t, c, ref, 1, false)
	first.PromptPayload.VariablesSchema["type"] = "tampered"
	second := expectResolution(t, c, ref, 1, true)
	if second.PromptPayload.VariablesSchema["type"] != "object" {
		t.Fatal("cache leaked caller mutation")
	}
	fixed := ref
	fixed.Alias, fixed.VersionNumber = "", 1
	expectResolution(t, c, fixed, 1, true)
	if aliasCalls.Load() != 1 || numberCalls.Load() != 0 {
		t.Fatal("fresh alias or immutable cache missed")
	}

	expire()
	version.Store(2)
	blocking.Store(true)
	expectResolution(t, c, ref, 1, true)
	waitSignal(t, entered)
	refresh := currentRefresh()
	var group sync.WaitGroup
	for range 50 {
		group.Go(func() {
			got, err := c.Resolve(t.Context(), ref)
			if err != nil || got.Number != 1 || !got.CacheHit {
				t.Errorf("stale resolution: %+v, %v", got, err)
			}
		})
	}
	group.Wait()
	if refresh == nil || currentRefresh() != refresh || aliasCalls.Load() != 2 {
		t.Fatal("concurrent stale reads must share the same background refresh")
	}
	finishRefresh(refresh)
	if aliasCalls.Load() != 2 {
		t.Fatalf("alias refreshed %d times", aliasCalls.Load())
	}
	expectResolution(t, c, ref, 2, true)

	expire()
	unavailable.Store(true)
	expectResolution(t, c, ref, 2, true)
	waitSignal(t, entered)
	finishRefresh(currentRefresh())
	expectResolution(t, c, ref, 2, true)
	waitSignal(t, entered)
	finishRefresh(currentRefresh())
	if aliasCalls.Load() != 4 {
		t.Fatal("outage did not trigger refresh")
	}

	third := fixed
	third.VersionNumber = 3
	expectResolution(t, c, third, 3, false)
	expectResolution(t, c, fixed, 1, false)
	if numberCalls.Load() != 2 {
		t.Fatalf("immutable LRU failed: %d requests", numberCalls.Load())
	}
}

func TestSDKFallbackAndSpan(t *testing.T) {
	payload := testPayload(t, "Hi {{name}}")
	ref := ResolveRequest{TenantID: "tn", ProjectID: "p", AssetID: "asset", VersionNumber: 1}
	var status atomic.Int64
	status.Store(503)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code := int(status.Load()); code != 200 {
			w.Header().Set(legacyRequestIDHeader, "trace-me")
			w.WriteHeader(code)
			_, _ = fmt.Fprint(w, "unavailable")
			return
		}
		_ = json.NewEncoder(w).Encode(testVersion(ref, ref.VersionNumber, payload))
	}))
	t.Cleanup(server.Close)
	c := newTestClient(t, ClientConfig{Endpoint: server.URL, HTTPClient: server.Client()})
	span := &recordingSpan{
		Span:   trace.SpanFromContext(context.Background()),
		values: map[attribute.Key]attribute.Value{},
	}
	ctx := trace.ContextWithSpan(t.Context(), span)
	text, manifest, err := c.RenderText(ctx, ref, nil, map[string]any{"name": "Ada"}, WithFallback(payload))
	if err != nil || text != "Hi Ada" {
		t.Fatalf("fallback = %q, %v", text, err)
	}
	if span.values["prompt.id"].AsString() != "asset" || !span.values["prompt.fallback_used"].AsBool() ||
		span.values["prompt.cache_hit"].AsBool() || span.values["prompt.variables_digest"].AsString() != manifest.VariablesDigest {
		t.Fatalf("fallback attributes %+v", span.values)
	}
	status.Store(403)
	_, err = c.Resolve(t.Context(), ref, WithFallback(payload))
	var httpErr *ErrorResponse
	if !errors.As(err, &httpErr) || httpErr.Status != 403 || httpErr.RequestID != "trace-me" {
		t.Fatalf("unexpected permission error %v", err)
	}
	status.Store(200)
	if _, _, err := c.RenderText(ctx, ref, nil, map[string]any{"name": "Ada"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.RenderText(ctx, ref, nil, map[string]any{"name": "Ada"}); err != nil {
		t.Fatal(err)
	}
	if span.values["prompt.id"].AsString() != "artifact" ||
		span.values["prompt.version_uri"].AsString() != testVersion(ref, 1, payload).VersionURI ||
		span.values["prompt.version_number"].AsInt64() != 1 || !span.values["prompt.cache_hit"].AsBool() ||
		span.values["prompt.fallback_used"].AsBool() {
		t.Fatalf("version attributes %+v", span.values)
	}
	ref.Alias, ref.VersionNumber = "latest", 0
	if _, err := c.Resolve(ctx, ref); err == nil {
		t.Fatal("resolved forbidden latest alias")
	}
}

func TestSDKDeadlineFallback(t *testing.T) {
	payload := testPayload(t, "Hi {{name}}")
	ref := ResolveRequest{TenantID: "tn", ProjectID: "p", AssetID: "asset", Alias: AliasProduction}
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	c := newTestClient(t, ClientConfig{Endpoint: server.URL, HTTPClient: server.Client()})
	span := &recordingSpan{Span: trace.SpanFromContext(t.Context()), values: map[attribute.Key]attribute.Value{}}
	parent := trace.ContextWithSpan(t.Context(), span)

	resolveCtx, cancelResolve := context.WithTimeout(parent, 50*time.Millisecond)
	defer cancelResolve()
	p, err := c.Resolve(resolveCtx, ref, WithFallback(payload))
	if err != nil || !p.FallbackUsed || p.CacheHit ||
		p.PromptPayload.CompiledTemplate != payload.CompiledTemplate ||
		!errors.Is(resolveCtx.Err(), context.DeadlineExceeded) {
		t.Fatalf("deadline resolve = %+v, %v (context %v)", p, err, resolveCtx.Err())
	}
	waitSignal(t, started)

	renderCtx, cancelRender := context.WithTimeout(parent, 50*time.Millisecond)
	defer cancelRender()
	got, manifest, err := c.RenderText(renderCtx, ref, nil, map[string]any{"name": "Ada"}, WithFallback(payload))
	if err != nil || got != "Hi Ada" || !errors.Is(renderCtx.Err(), context.DeadlineExceeded) {
		t.Fatalf("deadline render = %q, %v (context %v)", got, err, renderCtx.Err())
	}
	if span.values["prompt.id"].AsString() != ref.AssetID || !span.values["prompt.fallback_used"].AsBool() ||
		span.values["prompt.cache_hit"].AsBool() || span.values["prompt.variables_digest"].AsString() != manifest.VariablesDigest {
		t.Fatalf("deadline span attributes %+v", span.values)
	}

	canceled, cancel := context.WithCancel(parent)
	cancel()
	if _, err = c.Resolve(canceled, ref, WithFallback(payload)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled resolve err = %v, want context.Canceled", err)
	}
}

func TestSDKPrefersCacheOverExpiredDeadlineFallback(t *testing.T) {
	payload := testPayload(t, "Live {{name}}")
	fallback := testPayload(t, "Fallback {{name}}")
	ref := ResolveRequest{TenantID: "tn", ProjectID: "p", AssetID: "asset", Alias: AliasProduction}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(testVersion(ref, 1, payload))
	}))
	t.Cleanup(server.Close)
	c := newTestClient(t, ClientConfig{Endpoint: server.URL, HTTPClient: server.Client()})
	expectResolution(t, c, ref, 1, false)

	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	got, err := c.Resolve(expired, ref, WithFallback(fallback))
	if err != nil || !got.CacheHit || got.FallbackUsed ||
		got.PromptPayload.CompiledTemplate != payload.CompiledTemplate {
		t.Fatalf("expired deadline with warm cache = %+v, %v", got, err)
	}
}

type recordingSpan struct {
	trace.Span
	values map[attribute.Key]attribute.Value
}

func (*recordingSpan) IsRecording() bool { return true }

func (s *recordingSpan) SetAttributes(attrs ...attribute.KeyValue) {
	for _, a := range attrs {
		s.values[a.Key] = a.Value
	}
}

type customTransport func(*http.Request) (*http.Response, error)

func (f customTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSDKCancellationAndClose(t *testing.T) {
	var requests atomic.Int64
	started, stopped := make(chan struct{}), make(chan struct{})
	config := ClientConfig{Endpoint: "http://studio.local", HTTPClient: &http.Client{Transport: customTransport(
		func(r *http.Request) (*http.Response, error) {
			requests.Add(1)
			close(started)
			defer close(stopped)
			<-r.Context().Done()
			return nil, r.Context().Err()
		},
	)}}
	c := newTestClient(t, config)
	ref := ResolveRequest{TenantID: "tn", ProjectID: "p", AssetID: "asset", Alias: AliasStaging}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan error, 1)
	go func() { _, err := c.Resolve(ctx, ref); first <- err }()
	waitSignal(t, started)
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancellation %v", err)
	}
	select {
	case <-stopped:
		t.Fatal("caller canceled the shared request")
	default:
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, stopped)
	if _, err := c.Resolve(t.Context(), ref); !errors.Is(err, ErrClientClosed) {
		t.Fatalf("resolve after Close: %v", err)
	}
	if requests.Load() != 1 {
		t.Fatal("duplicate request")
	}
}

func TestRenderChatFallback(t *testing.T) {
	payload, err := promptspec.CompilePrompt(promptspec.PromptSourcePayload{
		SchemaVersion:  promptspec.PromptSchemaVersion,
		PromptType:     promptspec.TypeChat,
		TemplateSyntax: promptspec.TemplateSyntax,
		Body: promptspec.PromptBody{Messages: []promptspec.ChatMessageTemplate{
			{Role: promptspec.RolePlaceholder, Name: "history", Required: true},
			{Role: promptspec.RoleUser, Template: "{{question}}"},
		}},
		VariablesSchema: map[string]any{
			"type":     "object",
			"required": []string{"question"},
			"properties": map[string]any{
				"question": map[string]any{"type": "string"},
			},
		},
	}, nil, promptspec.CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	c := newTestClient(t, ClientConfig{Endpoint: server.URL})
	ref := ResolveRequest{TenantID: "t", ProjectID: "p", AssetID: "a", Alias: AliasPreview}
	span := &recordingSpan{Span: trace.SpanFromContext(t.Context()), values: map[attribute.Key]attribute.Value{}}
	ctx, cancel := context.WithTimeout(trace.ContextWithSpan(t.Context(), span), 50*time.Millisecond)
	defer cancel()
	messages, manifest, err := c.RenderChat(
		ctx,
		ref,
		nil,
		map[string]any{"question": "What now?"},
		map[string][]promptspec.RenderedMessage{
			"history": {{Role: promptspec.RoleAssistant, Content: "Hello"}},
		},
		WithFallback(payload),
	)
	if err != nil || len(messages) != 2 || messages[1].Content != "What now?" ||
		!strings.HasPrefix(manifest.VariablesDigest, "sha256:") {
		t.Fatalf("chat = %+v, %+v, %v", messages, manifest, err)
	}
	waitSignal(t, started)
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) || !span.values["prompt.fallback_used"].AsBool() ||
		span.values["prompt.id"].AsString() != ref.AssetID || span.values["prompt.variables_digest"].AsString() != manifest.VariablesDigest {
		t.Fatalf("deadline chat context %v, span attributes %+v", ctx.Err(), span.values)
	}
}
