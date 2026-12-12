package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"

	pv1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func TestLLMLimits(t *testing.T) {
	for _, cfg := range []LLMConfig{{Timeout: -1}, {MaxConcurrency: -1}, {BaseURL: "file:///invalid"}} {
		if _, err := NewLLM(cfg); err == nil {
			t.Fatal("accepted invalid config")
		}
	}
	if c, err := NewLLM(LLMConfig{}); c != nil || err != nil {
		t.Fatal("LLM must be optional")
	}
	c, err := NewLLM(LLMConfig{BaseURL: "https://unused.invalid"})
	if err != nil || c.Concurrency() != 4 || c.http.Timeout != time.Minute {
		t.Fatal("invalid defaults")
	}
	for _, mode := range []string{"oversize", "timeout", "upstream", "malformed", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			const key = "private-test-key"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/chat/completions" {
					t.Error("unexpected redirect")
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				switch mode {
				case "oversize":
					fmt.Fprintf(
						w,
						`{"choices":[{"message":{"content":"%s"}}]}`,
						strings.Repeat("x", 2<<20),
					)
				case "timeout":
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
						t.Error("request did not time out")
					}
				case "upstream":
					http.Error(w, key, 503)
				case "malformed":
					fmt.Fprint(w, key)
				case "redirect":
					http.Redirect(w, r, "/other", 307)
				}
			}))
			defer srv.Close()
			cfg := LLMConfig{BaseURL: srv.URL, APIKey: key}
			if mode == "timeout" {
				cfg.Timeout = 50 * time.Millisecond
			}
			llm, err := NewLLM(cfg)
			if err != nil {
				t.Fatal(err)
			}
			_, err = llm.Complete(t.Context(), pv1.PlaygroundModelSpec{Model: "model"}, nil, nil)
			if err == nil || strings.Contains(err.Error(), key) {
				t.Fatal("unsafe or missing error")
			}
		})
	}
}

func TestLLMSharedConcurrencyAndParameters(t *testing.T) {
	var active, peak atomic.Int32
	ready, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}

		if n == 2 {
			once.Do(func() { close(ready) })
		}
		<-release
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["temperature"] != 0.0 || body["top_p"] != 0.5 ||
			body["max_tokens"] != 9.0 ||
			r.Header.Get("Authorization") != "" {
			t.Error("invalid request options")
		}
		fmt.Fprint(w, `{"model":"resolved","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()
	llm, err := NewLLM(LLMConfig{BaseURL: srv.URL, MaxConcurrency: 2})
	if err != nil {
		t.Fatal(err)
	}
	spec := pv1.PlaygroundModelSpec{Model: "test", Temperature: new(0.0), TopP: new(0.5), MaxTokens: new(9)}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			out, err := llm.Complete(
				t.Context(),
				spec,
				[]promptspec.RenderedMessage{{Role: "user", Content: "hi"}},
				nil,
			)
			if err != nil || out.Output != "ok" || out.Model != "resolved" || out.FinishReason != "stop" {
				t.Error("bad result", out, err)
			}
		})
	}
	select {
	case <-ready:
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := llm.Complete(ctx, spec, nil, nil); err != context.Canceled {
			t.Error("queued request ignored cancellation")
		}
	case <-time.After(3 * time.Second):
		t.Error("missing concurrent calls")
	}
	close(release)
	wg.Wait()
	if peak.Load() != 2 {
		t.Fatalf("peak concurrency %d", peak.Load())
	}
}
