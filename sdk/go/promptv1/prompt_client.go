package promptv1

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/FlyTOmeLight/server-go/sdk"
	lru "github.com/hashicorp/golang-lru/v2"
	"golang.org/x/sync/singleflight"
	"resty.dev/v3"
)

// ErrClientClosed indicates that the SDK no longer accepts resolutions.
var ErrClientClosed = errors.New("prompt SDK client is closed")

// ClientConfig configures the SDK connection, credentials and caches.
type ClientConfig struct {
	// Endpoint is the absolute HTTP or HTTPS service URL.
	Endpoint string

	// Token sends a bearer credential. It is mutually exclusive with APIKey.
	Token string

	// APIKey sends a service or user API key as a bearer credential.
	APIKey string

	// Timeout bounds a shared remote resolution. Zero defaults to 30 seconds.
	Timeout time.Duration

	// CacheTTL defaults to 60 seconds. Stale aliases remain available during refresh.
	CacheTTL time.Duration

	// CacheCapacity bounds each alias and version cache. Zero defaults to 256.
	CacheCapacity int

	// HTTPClient supplies borrowed HTTP transport settings. Close leaves it available to its owner.
	HTTPClient *http.Client
}

// Client resolves immutable Prompt Studio versions and is safe for concurrent use.
type Client struct {
	request      func() *resty.Request
	closeHTTP    func() error
	credential   string
	timeout, ttl time.Duration
	lifetime     context.Context
	cancel       context.CancelFunc

	mu          sync.Mutex
	closed      bool
	calls       sync.WaitGroup
	flights     singleflight.Group
	aliases     *lru.Cache[ResolveRequest, aliasValue]
	refreshing  map[ResolveRequest]chan struct{}
	versions    *lru.Cache[versionKey, versionValue]
	numberIndex map[ResolveRequest]versionKey
}

// NewClient validates config and creates a Prompt Studio client.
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

	aliases, err := lru.New[ResolveRequest, aliasValue](config.CacheCapacity)
	if err != nil {
		return nil, err
	}
	numberIndex := make(map[ResolveRequest]versionKey)
	versions, err := lru.NewWithEvict(config.CacheCapacity, func(key versionKey, old versionValue) {
		if numberIndex[old.request] == key {
			delete(numberIndex, old.request)
		}
	})
	if err != nil {
		return nil, err
	}
	request, closeHTTP, err := newTransport(endpoint.String(), config.HTTPClient)
	if err != nil {
		return nil, err
	}
	lifetime, cancel := context.WithCancel(context.Background())
	return &Client{
		request: request, closeHTTP: closeHTTP, credential: credential,
		timeout: config.Timeout, ttl: config.CacheTTL, lifetime: lifetime, cancel: cancel,
		aliases: aliases, refreshing: make(map[ResolveRequest]chan struct{}),
		versions: versions, numberIndex: numberIndex,
	}, nil
}

func newTransport(endpoint string, borrowed *http.Client) (func() *resty.Request, func() error, error) {
	if borrowed == nil {
		// The shared resolution context owns the deadline, including subsecond timeouts.
		transport, err := sdk.NewClientWithConfig(&sdk.Config{Endpoint: endpoint, NoTimeout: true})
		if err != nil {
			return nil, nil, err
		}
		return transport.R, transport.Close, nil
	}

	// This framework version does not expose the underlying Resty client. Adapt
	// the borrowed HTTP settings once, so both paths use the same Resty requests.
	transport := borrowed.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client := resty.New().SetBaseURL(endpoint).
		SetTransport(borrowedTransport{RoundTripper: transport}).
		SetCookieJar(borrowed.Jar).
		SetTimeout(borrowed.Timeout)
	client.Client().CheckRedirect = borrowed.CheckRedirect
	return client.R, client.Close, nil
}

// borrowedTransport exposes RoundTrip without transferring ownership of the
// caller's idle connections to Resty.
type borrowedTransport struct{ http.RoundTripper }

// Close cancels active resolutions and closes the SDK-owned HTTP resources.
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	c.cancel()
	c.mu.Unlock()
	c.calls.Wait()
	return c.closeHTTP()
}
