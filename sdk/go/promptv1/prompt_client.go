package promptv1

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	spec "github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/constants"
	"github.com/FlyTOmeLight/server-go/sdk"
	lru "github.com/hashicorp/golang-lru/v2"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/singleflight"
	"resty.dev/v3"
)

// ErrClientClosed indicates that the SDK no longer accepts resolutions.
var ErrClientClosed = errors.New("prompt SDK client is closed")

// ClientConfig configures the connection, credentials and caches.
type ClientConfig struct {
	Endpoint      string        // Endpoint is the absolute HTTP(S) service URL.
	Token         string        // Token is a bearer credential, exclusive with APIKey.
	APIKey        string        // APIKey is a service or user key sent as a bearer credential.
	Timeout       time.Duration // Timeout defaults to 30 seconds for reads and one hour for inference.
	CacheTTL      time.Duration // CacheTTL defaults to 60 seconds and allows stale reads while refreshing.
	CacheCapacity int           // CacheCapacity bounds each cache and defaults to 256.
	HTTPClient    *http.Client  // HTTPClient supplies borrowed HTTP transport settings.
}

type requestClient interface {
	R() *resty.Request
	Close() error
}

// borrowedTransport forwards requests without letting Resty close the owner's idle connections.
type borrowedTransport struct{ http.RoundTripper }

type snapshot struct {
	data    []byte
	expires time.Time
}

type unavailableError struct{ error }

func (e *unavailableError) Unwrap() error { return e.error }

// Client resolves immutable Prompt Studio versions and is safe for concurrent use.
type Client struct {
	http             requestClient
	credential       string
	timeout, ttl     time.Duration
	inferenceTimeout time.Duration
	lifetime         context.Context
	cancel           context.CancelFunc
	mu               sync.Mutex
	calls            sync.WaitGroup
	flights          singleflight.Group
	aliases          *lru.Cache[ResolveRequest, snapshot]
	refreshing       map[ResolveRequest]struct{}
	versions         *lru.Cache[ResolveRequest, []byte]
}

// NewClient validates config and creates a Prompt Studio client.
func NewClient(cfg ClientConfig) (*Client, error) {
	u, err := url.Parse(cfg.Endpoint)
	cred := cmp.Or(cfg.Token, cfg.APIKey)
	switch {
	case err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "":
		return nil, errors.New("prompt SDK endpoint must be an absolute HTTP(S) URL")
	case cfg.Token != "" && cfg.APIKey != "":
		return nil, errors.New("provide either Token or APIKey")
	case strings.TrimSpace(cred) != cred || strings.ContainsAny(cred, "\r\n"):
		return nil, errors.New("invalid prompt SDK bearer token")
	case cfg.Timeout < 0 || cfg.CacheTTL < 0 || cfg.CacheCapacity < 0:
		return nil, errors.New("prompt SDK timeout, cache TTL and capacity must be nonnegative")
	}
	capSize := cmp.Or(cfg.CacheCapacity, 256)
	c := &Client{
		inferenceTimeout: cmp.Or(
			cfg.Timeout,
			time.Hour,
		),
		credential: cred,
		timeout:    cmp.Or(cfg.Timeout, 30*time.Second),
		ttl:        cmp.Or(cfg.CacheTTL, time.Minute),
		refreshing: make(map[ResolveRequest]struct{}),
	}
	c.aliases, _ = lru.New[ResolveRequest, snapshot](capSize)
	c.versions, _ = lru.New[ResolveRequest, []byte](capSize)
	if cfg.HTTPClient == nil {
		c.http, err = sdk.NewClientWithConfig(&sdk.Config{Endpoint: u.String(), NoTimeout: true})
	} else {
		hc := *cfg.HTTPClient
		hc.Transport = borrowedTransport{RoundTripper: cmp.Or(hc.Transport, http.DefaultTransport)}
		c.http = resty.NewWithClient(&hc).SetBaseURL(u.String()).
			SetRequestMiddlewares(propagateRequest, resty.MiddlewareRequestCreate)
	}
	if err != nil {
		return nil, err
	}
	c.lifetime, c.cancel = context.WithCancel(context.Background())
	return c, nil
}

// Close cancels active resolutions and closes SDK-owned HTTP resources.
func (c *Client) Close() error {
	c.mu.Lock()
	c.cancel()
	c.mu.Unlock()
	c.calls.Wait()
	return c.http.Close()
}

type resolveOptions struct {
	fallback []byte
	err      error
}

// ResolveOption configures one call to Resolve.
type ResolveOption func(*resolveOptions)

// WithFallback supplies a per-call fallback for outages and deadline expiry.
func WithFallback(payload spec.PromptVersionPayload) ResolveOption {
	raw, err := json.Marshal(ProjectVersion{Kind: AssetKindPrompt, PromptPayload: &payload})
	return func(opt *resolveOptions) { opt.fallback, opt.err = raw, err }
}

// Resolve returns an independently owned snapshot for a fixed number or release alias.
func (c *Client) Resolve(ctx context.Context, req ResolveRequest, options ...ResolveOption) (*ResolveResponse, error) {
	var opt resolveOptions
	for _, fn := range options {
		fn(&opt)
	}
	if err := cmp.Or(validateRequest(req), opt.err); err != nil {
		return nil, err
	}
	if ctx.Err() == context.Canceled {
		return nil, context.Canceled
	}
	c.mu.Lock()
	if c.lifetime.Err() != nil {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	raw := c.cached(ctx, req)
	var call <-chan singleflight.Result
	if raw == nil && ctx.Err() == nil {
		call = c.startFlight(ctx, req)
	}
	c.mu.Unlock()
	if raw != nil {
		return resolved(raw, true)
	}
	var res singleflight.Result
	select {
	case res = <-call:
	case <-ctx.Done():
		select {
		case res = <-call:
		default:
		}
		if res.Val == nil || res.Err != nil {
			res.Err = ctx.Err()
		}
	}
	switch {
	case ctx.Err() == context.Canceled:
		return nil, context.Canceled
	case res.Err == nil:
		return resolved(res.Val.([]byte), false)
	case opt.fallback == nil || res.Err != context.DeadlineExceeded && !canFallback(res.Err):
		return nil, res.Err
	}
	out, err := resolved(opt.fallback, false)
	if err == nil {
		out.AssetID, out.FallbackUsed = req.AssetID, true
	}
	return out, err
}

func (c *Client) cached(ctx context.Context, req ResolveRequest) []byte {
	if req.Alias == "" {
		raw, _ := c.versions.Get(req)
		return raw
	}
	entry, ok := c.aliases.Get(req)
	if _, busy := c.refreshing[req]; ok && !busy && !time.Now().Before(entry.expires) {
		c.refreshing[req] = struct{}{}
		call := c.startFlight(ctx, req)
		c.calls.Go(func() {
			<-call
			c.mu.Lock()
			delete(c.refreshing, req)
			c.mu.Unlock()
		})
	}
	return entry.data
}

func (c *Client) startFlight(ctx context.Context, req ResolveRequest) <-chan singleflight.Result {
	_, sel := req.selector()
	key := strings.Join([]string{req.TenantID, req.ProjectID, req.AssetID, sel}, "\x00")
	return c.flights.DoChan(key, func() (any, error) { return c.load(ctx, req) })
}

func validateRequest(req ResolveRequest) error {
	for _, id := range [...]string{req.TenantID, req.AssetID, cmp.Or(req.ProjectID, req.TenantID)} {
		bad := strings.ContainsAny(id, "/\\") || strings.ContainsFunc(id, unicode.IsControl)
		if id == "" || id == "." || id == ".." || !utf8.ValidString(id) ||
			utf8.RuneCountInString(id) > 64 || strings.TrimSpace(id) != id || bad {
			return errors.New("invalid tenant, project or prompt asset ID")
		}
	}
	if req.Alias == "" && req.VersionNumber > 0 || req.Alias.Valid() && req.VersionNumber == 0 {
		return nil
	}
	return errors.New("provide a positive version number or release alias")
}

func (req ResolveRequest) selector() (string, string) {
	if req.Alias != "" {
		return "alias", string(req.Alias)
	}
	return "version", strconv.FormatInt(req.VersionNumber, 10)
}

func (c *Client) load(parent context.Context, req ResolveRequest) (any, error) {
	c.mu.Lock()
	if c.lifetime.Err() != nil {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	c.calls.Add(1)
	c.mu.Unlock()
	defer c.calls.Done()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), c.timeout)
	defer cancel()
	defer context.AfterFunc(c.lifetime, cancel)()
	data, version, err := c.fetch(ctx, req)
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.lifetime.Err() != nil:
		return nil, ErrClientClosed
	case err == nil:
		ref := req
		ref.Alias, ref.VersionNumber = "", version
		c.versions.Add(ref, data)
		if req.Alias != "" {
			c.aliases.Add(req, snapshot{data: data, expires: time.Now().Add(c.ttl)})
		}
	case !canFallback(err):
		c.aliases.Remove(req)
	}
	return data, err
}

func propagateRequest(_ *resty.Client, r *resty.Request) error {
	ctx := r.Context()
	if id, _ := ctx.Value(constants.KeyRequestID).(string); id != "" {
		r.SetHeader(constants.HeaderRequestID, id)
	}
	prop := otel.GetTextMapPropagator()
	if len(prop.Fields()) == 0 {
		prop = propagation.TraceContext{}
	}
	prop.Inject(ctx, propagation.HeaderCarrier(r.Header))
	return nil
}

func (c *Client) fetch(ctx context.Context, req ResolveRequest) ([]byte, int64, error) {
	headers := map[string]string{"Accept": "application/json", constants.HeaderTenantID: req.TenantID}
	if req.ProjectID != "" {
		headers[constants.HeaderProjectID] = req.ProjectID
	}
	q, sel := req.selector()
	r := c.http.R().SetContext(ctx).SetHeaders(headers).SetAuthToken(c.credential)
	r.SetPathParam("id", req.AssetID).SetQueryParam(q, sel).SetResponseDoNotParse(true)
	resp, err := r.Get("/v1/prompts/{id}/resolve")
	if err != nil || resp == nil || resp.RawResponse == nil {
		err = cmp.Or(sdk.Complete(resp, err), errors.New("Prompt Studio returned no HTTP response"))
		return nil, 0, &unavailableError{error: err}
	}
	raw := resp.RawResponse
	defer raw.Body.Close()
	if status := raw.StatusCode; status != http.StatusOK {
		detail := sdk.DecodeError(status, raw.Body)
		h := raw.Header
		detail.RequestID = cmp.Or(detail.RequestID, h.Get(constants.HeaderRequestID), h.Get("X-Request-ID"))
		if status >= 500 || status == http.StatusTooManyRequests {
			return nil, 0, &unavailableError{error: detail}
		}
		return nil, 0, detail
	}
	const maxResponse = 1 << 20
	data, err := io.ReadAll(io.LimitReader(raw.Body, maxResponse+1))
	if err != nil {
		return nil, 0, &unavailableError{error: err}
	}
	if len(data) > maxResponse {
		return nil, 0, errors.New("prompt resolution response is too large")
	}
	var v ProjectVersion
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, 0, err
	}
	uri, err := spec.ParseArtifactURI(v.VersionURI)
	p := v.PromptPayload
	if err != nil || v.AssetID != req.AssetID || v.Kind != AssetKindPrompt || p == nil ||
		p.SchemaVersion != spec.PromptSchemaVersion || p.TemplateSyntax != spec.TemplateSyntax ||
		v.Number < 1 || req.VersionNumber > 0 && req.VersionNumber != v.Number || v.VersionID == "" ||
		uri.VersionID != v.VersionID || uri.ArtifactType != string(AssetKindPrompt) ||
		uri.TenantID != req.TenantID || uri.ProjectID != req.ProjectID {
		return nil, 0, errors.New("invalid or out-of-scope prompt resolution")
	}
	return data, v.Number, nil
}

func resolved(raw []byte, hit bool) (*ResolveResponse, error) {
	out := &ResolveResponse{CacheHit: hit}
	if err := json.Unmarshal(raw, &out.ProjectVersion); err != nil {
		return nil, err
	}
	return out, nil
}

func canFallback(err error) bool { _, ok := errors.AsType[*unavailableError](err); return ok }

// RenderText renders a resolved text prompt and attaches its provenance to the active span.
func (p *ResolveResponse) RenderText(ctx context.Context, defaults, vars map[string]any) (
	string, spec.RenderManifest, error,
) {
	if p == nil || p.PromptPayload == nil {
		return "", spec.RenderManifest{}, errors.New("resolved prompt payload is required")
	}
	text, m, err := spec.RenderText(*p.PromptPayload, defaults, vars)
	p.record(ctx, m)
	return text, m, err
}

// RenderChat renders a resolved chat prompt and attaches its provenance to the active span.
func (p *ResolveResponse) RenderChat(
	ctx context.Context, defaults, vars map[string]any, slots map[string][]spec.RenderedMessage,
) ([]spec.RenderedMessage, spec.RenderManifest, error) {
	if p == nil || p.PromptPayload == nil {
		return nil, spec.RenderManifest{}, errors.New("resolved prompt payload is required")
	}
	msgs, m, err := spec.RenderChat(*p.PromptPayload, defaults, vars, slots)
	p.record(ctx, m)
	return msgs, m, err
}

// RenderText resolves a prompt and renders its text template.
func (c *Client) RenderText(
	ctx context.Context, req ResolveRequest, defaults, vars map[string]any, opts ...ResolveOption,
) (string, spec.RenderManifest, error) {
	p, err := c.Resolve(ctx, req, opts...)
	if err != nil {
		return "", spec.RenderManifest{}, err
	}
	return p.RenderText(ctx, defaults, vars)
}

// RenderChat resolves a prompt and renders its chat messages.
func (c *Client) RenderChat(
	ctx context.Context, req ResolveRequest, defaults, vars map[string]any,
	slots map[string][]spec.RenderedMessage, opts ...ResolveOption,
) ([]spec.RenderedMessage, spec.RenderManifest, error) {
	p, err := c.Resolve(ctx, req, opts...)
	if err != nil {
		return nil, spec.RenderManifest{}, err
	}
	return p.RenderChat(ctx, defaults, vars, slots)
}

func (p *ResolveResponse) record(ctx context.Context, m spec.RenderManifest) {
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return
	}
	id := p.AssetID
	if uri, err := spec.ParseArtifactURI(p.VersionURI); err == nil {
		id = uri.ArtifactID
	}
	span.SetAttributes(
		attribute.String("prompt.id", id), attribute.String("prompt.version_uri", p.VersionURI),
		attribute.Int64("prompt.version_number", p.Number),
		attribute.String("prompt.variables_digest", m.VariablesDigest),
		attribute.Bool("prompt.cache_hit", p.CacheHit),
		attribute.Bool("prompt.fallback_used", p.FallbackUsed),
	)
}
