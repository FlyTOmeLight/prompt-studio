package promptv1

import (
	"container/list"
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

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/constants"
	"github.com/FlyTOmeLight/server-go/sdk"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

var ErrClientClosed = errors.New("prompt SDK client is closed")

type ClientConfig struct {
	Endpoint string
	Token    string
	APIKey   string
	Timeout  time.Duration

	// CacheTTL defaults to 60 seconds. An expired alias is returned while a
	// refresh runs, and stays available if the refresh fails temporarily.
	CacheTTL time.Duration

	// CacheCapacity bounds each cache, for aliases and immutable versions.
	// Zero defaults to 256 entries per cache.
	CacheCapacity int

	// HTTPClient, when provided, is borrowed. Close leaves it available to its owner.
	HTTPClient *http.Client
}

type Client struct {
	endpoint, credential string
	timeout, ttl         time.Duration
	http                 *http.Client
	transport            *sdk.Client
	lifetime             context.Context
	cancel               context.CancelFunc

	mu          sync.Mutex
	closed      bool
	calls       sync.WaitGroup
	pending     map[ResolveRequest]*flight
	aliases     lru[ResolveRequest, aliasValue]
	versions    lru[versionKey, versionValue]
	numberIndex map[ResolveRequest]versionKey
}

type flight struct {
	done   chan struct{}
	result []byte
	err    error
}

type aliasValue struct {
	result  []byte
	expires time.Time
}

type versionKey struct {
	tenantID, projectID, uri string
}

type versionValue struct {
	request ResolveRequest
	key     versionKey
	result  []byte
}

func NewClient(config ClientConfig) (*Client, error) {
	endpoint, err := url.Parse(config.Endpoint)
	if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.ForceQuery || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, errors.New(
			"prompt SDK endpoint must be an absolute HTTP(S) URL without credentials, query, or fragment",
		)
	}
	if config.Token != "" && config.APIKey != "" {
		return nil, errors.New("provide either Token or APIKey")
	}
	credential := config.Token
	if credential == "" {
		credential = config.APIKey
	}
	if strings.TrimSpace(credential) != credential || strings.ContainsAny(credential, "\r\n") {
		return nil, errors.New("invalid prompt SDK bearer token")
	}
	if config.Timeout < 0 || config.CacheTTL < 0 || config.CacheCapacity < 0 {
		return nil, errors.New("prompt SDK timeout, cache TTL and capacity must be nonnegative")
	}
	if config.Timeout == 0 {
		config.Timeout = 30 * time.Second
	}
	if config.CacheTTL == 0 {
		config.CacheTTL = time.Minute
	}
	if config.CacheCapacity == 0 {
		config.CacheCapacity = 256
	}
	var transport *sdk.Client
	if config.HTTPClient == nil {
		// The shared request context owns the deadline, including subsecond timeouts.
		transport, err = sdk.NewClientWithConfig(&sdk.Config{Endpoint: endpoint.String(), NoTimeout: true})
		if err != nil {
			return nil, err
		}
	}
	lifetime, cancel := context.WithCancel(context.Background())
	return &Client{
		endpoint:   strings.TrimRight(endpoint.String(), "/"),
		credential: credential,
		timeout:    config.Timeout,
		ttl:        config.CacheTTL,
		http:       config.HTTPClient,
		transport:  transport,
		lifetime:   lifetime,
		cancel:     cancel,
		pending: make(
			map[ResolveRequest]*flight,
		),
		aliases: newLRU[ResolveRequest, aliasValue](config.CacheCapacity),
		versions: newLRU[versionKey, versionValue](
			config.CacheCapacity,
		),
		numberIndex: make(map[ResolveRequest]versionKey),
	}, nil
}

func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	c.cancel()
	c.mu.Unlock()
	c.calls.Wait()
	if c.transport != nil {
		return c.transport.Close()
	}
	return nil
}

type resolveOptions struct {
	fallback []byte
	err      error
}

type ResolveOption func(*resolveOptions)

// WithFallback supplies compiled prompt content for an unavailable server.
// The SDK applies it to the current call only and never caches the fallback.
func WithFallback(payload promptspec.PromptVersionPayload) ResolveOption {
	raw, err := json.Marshal(payload)
	return func(opt *resolveOptions) { opt.fallback, opt.err = raw, err }
}

// Resolve returns an independently owned snapshot for a fixed number or release alias.
func (c *Client) Resolve(ctx context.Context, req ResolveRequest, options ...ResolveOption) (*ResolveResponse, error) {
	if err := validateRequest(req); err != nil {
		return nil, err
	}
	var opt resolveOptions
	for _, option := range options {
		option(&opt)
	}
	if opt.err != nil {
		return nil, opt.err
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, ctx.Err()
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	if req.Alias != "" {
		if value, ok := c.aliases.get(req); ok {
			if !time.Now().Before(value.expires) {
				c.start(ctx, req)
			}
			c.mu.Unlock()
			return resolved(value.result, true)
		}
	} else if uri, ok := c.numberIndex[req]; ok {
		if value, ok := c.versions.get(uri); ok {
			c.mu.Unlock()
			return resolved(value.result, true)
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		c.mu.Unlock()
		return opt.resolveFallback(req, ctx.Err())
	}
	call := c.start(ctx, req)
	c.mu.Unlock()

	select {
	case <-call.done:
		if call.err == nil {
			return resolved(call.result, false)
		}
		if !canFallback(call.err) {
			return nil, call.err
		}
		return opt.resolveFallback(req, call.err)
	case <-ctx.Done():
		select {
		case <-call.done:
			if call.err == nil {
				return resolved(call.result, false)
			}
		default:
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		return opt.resolveFallback(req, ctx.Err())
	}
}

func (opt resolveOptions) resolveFallback(req ResolveRequest, cause error) (*ResolveResponse, error) {
	if len(opt.fallback) == 0 {
		return nil, cause
	}
	var payload promptspec.PromptVersionPayload
	if err := json.Unmarshal(opt.fallback, &payload); err != nil {
		return nil, err
	}
	return &ResolveResponse{
		ProjectVersion: ProjectVersion{AssetID: req.AssetID, Kind: "prompt", PromptPayload: &payload},
		FallbackUsed:   true,
	}, nil
}

func validateRequest(req ResolveRequest) error {
	for _, id := range []string{req.TenantID, req.ProjectID, req.AssetID} {
		if id == "" || id == "." || id == ".." || strings.TrimSpace(id) != id || !utf8.ValidString(id) ||
			utf8.RuneCountInString(
				id,
			) > 64 || strings.ContainsAny(id, "/\\") || strings.IndexFunc(id, unicode.IsControl) >= 0 {
			return errors.New("invalid tenant, project or prompt asset ID")
		}
	}
	if req.Alias != "" {
		if req.VersionNumber == 0 &&
			(req.Alias == "staging" || req.Alias == "preview" || req.Alias == "production") {
			return nil
		}
	} else if req.VersionNumber > 0 {
		return nil
	}
	return errors.New("provide a positive version number or one of staging, preview and production")
}

// start shares one request across both initial lookups and stale refreshes. The
// client owns the request lifetime; a caller may independently stop waiting.
func (c *Client) start(parent context.Context, req ResolveRequest) *flight {
	if call := c.pending[req]; call != nil {
		return call
	}
	call := &flight{done: make(chan struct{})}
	c.pending[req] = call
	c.calls.Add(1)
	go func() {
		defer c.calls.Done()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), c.timeout)
		defer cancel()
		stop := context.AfterFunc(c.lifetime, cancel)
		defer stop()
		data, version, err := c.fetch(ctx, req)
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.closed {
			err = ErrClientClosed
		} else if err == nil {
			c.remember(req, version, data)
		} else if req.Alias != "" && !canFallback(err) {
			// A definitive 4xx (for example revoked access or a removed alias)
			// invalidates the previous alias. Outages preserve the stale value.
			c.aliases.remove(req)
		}
		call.result, call.err = data, err
		delete(c.pending, req)
		close(call.done)
	}()
	return call
}

func (c *Client) remember(req ResolveRequest, version ProjectVersion, data []byte) {
	versionRef := req
	versionRef.Alias, versionRef.VersionNumber = "", version.Number
	key := versionKey{tenantID: req.TenantID, projectID: req.ProjectID, uri: version.VersionURI}
	if expired, removed := c.versions.put(key, versionValue{request: versionRef, key: key, result: data}); removed {
		if c.numberIndex[expired.request] == expired.key {
			delete(c.numberIndex, expired.request)
		}
	}
	c.numberIndex[versionRef] = key
	if req.Alias != "" {
		c.aliases.put(req, aliasValue{result: data, expires: time.Now().Add(c.ttl)})
	}
}

func resolved(raw []byte, hit bool) (*ResolveResponse, error) {
	out := &ResolveResponse{CacheHit: hit}
	if err := json.Unmarshal(raw, &out.ProjectVersion); err != nil {
		return nil, err
	}
	return out, nil
}

type unavailableError struct{ cause error }

func (e *unavailableError) Error() string { return e.cause.Error() }

func (e *unavailableError) Unwrap() error { return e.cause }

func canFallback(err error) bool {
	var unavailable *unavailableError
	return errors.As(err, &unavailable)
}

func (c *Client) fetch(ctx context.Context, req ResolveRequest) ([]byte, ProjectVersion, error) {
	var version ProjectVersion
	address := c.endpoint + "/v1/tenants/" + url.PathEscape(
		req.TenantID,
	) + "/projects/" + url.PathEscape(
		req.ProjectID,
	) +
		"/prompts/" + url.PathEscape(
		req.AssetID,
	) + "/resolve"
	query := url.Values{}
	if req.Alias != "" {
		query.Set("alias", req.Alias)
	} else {
		query.Set("version", strconv.FormatInt(req.VersionNumber, 10))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"?"+query.Encode(), nil)
	if err != nil {
		return nil, version, err
	}
	request.Header.Set("Accept", "application/json")
	if c.credential != "" {
		request.Header.Set("Authorization", "Bearer "+c.credential)
	}
	if id, ok := ctx.Value(constants.KeyRequestID).(string); ok && id != "" {
		request.Header.Set(constants.HeaderRequestID, id)
	}
	prop := otel.GetTextMapPropagator()
	if len(prop.Fields()) == 0 {
		prop = propagation.TraceContext{}
	}
	prop.Inject(ctx, propagation.HeaderCarrier(request.Header))
	response, err := c.send(request)
	if err != nil {
		return nil, version, &unavailableError{cause: err}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		detail := sdk.DecodeError(response.StatusCode, response.Body)
		if detail.RequestID == "" {
			detail.RequestID = response.Header.Get(constants.HeaderRequestID)
		}
		if detail.RequestID == "" {
			detail.RequestID = response.Header.Get("X-Request-ID")
		}
		if response.StatusCode >= 500 || response.StatusCode == http.StatusTooManyRequests {
			return nil, version, &unavailableError{cause: detail}
		}
		return nil, version, detail
	}
	const maxResponse = 1 << 20
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		return nil, version, &unavailableError{cause: err}
	}
	if len(data) > maxResponse {
		return nil, version, errors.New("prompt resolution response is too large")
	}
	if err := json.Unmarshal(data, &version); err != nil {
		return nil, version, err
	}
	uri, err := promptspec.ParseArtifactURI(version.VersionURI)
	if err != nil || version.AssetID != req.AssetID || version.Kind != "prompt" || version.PromptPayload == nil ||
		version.PromptPayload.SchemaVersion != promptspec.PromptSchemaVersion ||
		version.PromptPayload.TemplateSyntax != promptspec.TemplateSyntax ||
		version.Number < 1 || (req.VersionNumber > 0 && req.VersionNumber != version.Number) ||
		version.VersionID == "" || uri.VersionID != version.VersionID || uri.ArtifactType != "prompt" ||
		uri.TenantID != req.TenantID || uri.ProjectID != req.ProjectID {
		return nil, version, errors.New("invalid or out-of-scope prompt resolution")
	}
	return data, version, nil
}

func (c *Client) send(request *http.Request) (*http.Response, error) {
	if c.http != nil {
		return c.http.Do(request)
	}
	response, err := c.transport.R().SetContext(request.Context()).SetHeaderMultiValues(request.Header).
		SetResponseDoNotParse(true).Get(request.URL.String())
	if err != nil {
		return nil, err
	}
	if response == nil || response.RawResponse == nil {
		return nil, errors.New("Prompt Studio returned no HTTP response")
	}
	return response.RawResponse, nil
}

type lruEntry[K comparable, V any] struct {
	key   K
	value V
}

type lru[K comparable, V any] struct {
	capacity int
	order    *list.List
	items    map[K]*list.Element
}

func newLRU[K comparable, V any](capacity int) lru[K, V] {
	return lru[K, V]{capacity: capacity, order: list.New(), items: make(map[K]*list.Element)}
}

func (l *lru[K, V]) get(key K) (V, bool) {
	var zero V
	item := l.items[key]
	if item == nil {
		return zero, false
	}
	l.order.MoveToFront(item)
	return item.Value.(lruEntry[K, V]).value, true
}

func (l *lru[K, V]) put(key K, value V) (V, bool) {
	var zero V
	entry := lruEntry[K, V]{key: key, value: value}
	if item := l.items[key]; item != nil {
		item.Value = entry
		l.order.MoveToFront(item)
		return zero, false
	}
	l.items[key] = l.order.PushFront(entry)
	if l.order.Len() <= l.capacity {
		return zero, false
	}
	old := l.order.Back().Value.(lruEntry[K, V])
	l.remove(old.key)
	return old.value, true
}

func (l *lru[K, V]) remove(key K) {
	if item := l.items[key]; item != nil {
		l.order.Remove(item)
		delete(l.items, key)
	}
}
