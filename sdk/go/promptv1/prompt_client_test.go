package promptv1

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	spec "github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/constants"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type span struct {
	trace.Span
	attrs []attribute.KeyValue
}

func (*span) IsRecording() bool { return true }

func (s *span) SetAttributes(a ...attribute.KeyValue) { s.attrs = append(s.attrs, a...) }

func TestResolve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const raw = `{"assetID":"asset","kind":"prompt","number":1,"versionID":"v","versionURI":"artifact://tn/projects/p/artifacts/prompt/a/versions/v",` +
			`"promptPayload":{"schemaVersion":"prompt/v1","promptType":"text","templateSyntax":"mustache-strict/v1","variablesSchema":{"type":"object"},"compiledTemplate":"hi"}}`
		calls, status, ctx, blk := 0, 200, t.Context(), make(chan struct{})
		close(blk)
		ok := func(cond bool, a ...any) {
			t.Helper()
			if !cond {
				t.Fatal(a...)
			}
		}
		var lastErr error
		tr := roundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.Path != "/v1/prompts/asset/resolve" || r.Header.Get(constants.HeaderProjectID) != "p" {
				t.Errorf("bad req %s %v", r.URL, r.Header)
			}
			select {
			case <-blk:
				body := io.NopCloser(strings.NewReader(raw))
				return &http.Response{StatusCode: status, Body: body}, nil
			case <-r.Context().Done():
				lastErr = r.Context().Err()
				return nil, lastErr
			}
		})
		c, err := NewClient(ClientConfig{Endpoint: "http://s", HTTPClient: &http.Client{Transport: tr}})
		ok(err == nil, err)
		defer c.Close()
		al := ResolveRequest{TenantID: "tn", ProjectID: "p", AssetID: "asset", Alias: AliasProduction}
		fx := ResolveRequest{TenantID: "tn", ProjectID: "p", AssetID: "asset", VersionNumber: 1}
		init, err := c.Resolve(ctx, al)
		ok(err == nil && !init.CacheHit && !init.FallbackUsed, init, err)
		pl := *init.PromptPayload
		chk := func(cx context.Context, r ResolveRequest, hit, fb bool, want error) {
			t.Helper()
			g, err := c.Resolve(cx, r, WithFallback(pl))
			ok(errors.Is(err, want) && (err != nil || g.CacheHit == hit && g.FallbackUsed == fb), r, g, err)
		}
		exp, cancel := context.WithDeadline(ctx, time.Now())
		defer cancel()
		chk(exp, fx, true, false, nil)
		time.Sleep(time.Minute)
		blk = make(chan struct{})
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() { chk(ctx, al, true, false, nil) })
		}
		wg.Wait()
		synctest.Wait()
		ok(calls == 2, calls)
		close(blk)
		synctest.Wait()
		fx.VersionNumber++
		status = 403
		_, err = c.Resolve(ctx, fx, WithFallback(pl))
		ok(err != nil, "403 fell back")
		status = 503
		chk(ctx, fx, false, true, nil)
		chk(exp, fx, false, true, nil)
		can, stop := context.WithCancel(ctx)
		stop()
		chk(can, al, false, false, context.Canceled)
		s := new(span)
		got, m, err := c.RenderText(trace.ContextWithSpan(ctx, s), al, nil, nil)
		ok(err == nil && got == "hi" &&
			slices.Contains(s.attrs, attribute.String("prompt.variables_digest", m.VariablesDigest)) &&
			slices.Contains(s.attrs, attribute.Int64("prompt.version_number", 1)) &&
			slices.Contains(s.attrs, attribute.Bool("prompt.cache_hit", true)), got, s.attrs, err)
		pl.PromptType, pl.CompiledTemplate = spec.TypeChat, ""
		pl.CompiledMessages = []spec.ChatMessageTemplate{{Role: spec.RoleUser, Template: "hi"}}
		msgs, _, err := c.RenderChat(exp, fx, nil, nil, nil, WithFallback(pl))
		ok(err == nil && len(msgs) == 1 && msgs[0].Content == "hi", msgs, err)
		time.Sleep(time.Minute)
		n, status := calls, 503
		chk(ctx, al, true, false, nil)
		synctest.Wait()
		ok(calls == n+1, calls)
		g, err := c.Resolve(ctx, al)
		ok(err == nil && g.CacheHit && g.VersionID == "v", g, err)
		synctest.Wait()
		al2, al3 := al, al
		al2.Alias, al3.Alias, status, blk = AliasStaging, AliasPreview, 200, make(chan struct{})
		n = calls
		c1, cancel1 := context.WithCancel(ctx)
		var g1, g2, g3 error
		done1 := make(chan struct{})
		wg.Go(func() { _, g1 = c.Resolve(c1, al2); close(done1) })
		synctest.Wait()
		ok(calls == n+1, calls)
		wg.Go(func() { _, g2 = c.Resolve(ctx, al2) })
		synctest.Wait()
		cancel1()
		<-done1
		synctest.Wait()
		ok(errors.Is(g1, context.Canceled) && calls == n+1, g1, calls)
		close(blk)
		wg.Wait()
		ok(g2 == nil && calls == n+1, g2, calls)
		blk, t0, n := make(chan struct{}), time.Now(), calls
		wg.Go(func() { _, g3 = c.Resolve(ctx, al3) })
		synctest.Wait()
		ok(calls == n+1, calls)
		ce := c.Close()
		wg.Wait()
		_, post := c.Resolve(ctx, al3)
		ok(ce == nil && time.Since(t0) == 0 && errors.Is(lastErr, context.Canceled) &&
			(errors.Is(g3, ErrClientClosed) || errors.Is(g3, context.Canceled)) &&
			errors.Is(post, ErrClientClosed), ce, lastErr, g3, post)
	})
}
