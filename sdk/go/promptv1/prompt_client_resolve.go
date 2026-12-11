package promptv1

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/constants"
	"github.com/FlyTOmeLight/server-go/sdk"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"golang.org/x/sync/singleflight"
)

const legacyRequestIDHeader = "X-Request-ID"

type aliasValue struct {
	result  []byte
	expires time.Time
}

type versionKey struct {
	tenantID, projectID, uri string
}

type versionValue struct {
	request ResolveRequest
	result  []byte
}

type resolveOptions struct {
	fallback []byte
	err      error
}

// ResolveOption configures one call to Resolve.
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
		if value, ok := c.aliases.Get(req); ok {
			if !time.Now().Before(value.expires) {
				c.refreshAlias(ctx, req)
			}
			c.mu.Unlock()
			return resolved(value.result, true)
		}
	} else if uri, ok := c.numberIndex[req]; ok {
		if value, ok := c.versions.Get(uri); ok {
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
	case result := <-call:
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		if result.Err == nil {
			return resolved(result.Val.([]byte), false)
		}
		if !canFallback(result.Err) {
			return nil, result.Err
		}
		return opt.resolveFallback(req, result.Err)
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		select {
		case result := <-call:
			if result.Err == nil {
				return resolved(result.Val.([]byte), false)
			}
		default:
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
		ProjectVersion: ProjectVersion{AssetID: req.AssetID, Kind: AssetKindPrompt, PromptPayload: &payload},
		FallbackUsed:   true,
	}, nil
}

func validateRequest(req ResolveRequest) error {
	ids := []string{req.TenantID, req.AssetID}
	if req.ProjectID != "" {
		ids = append(ids, req.ProjectID)
	}
	for _, id := range ids {
		if id == "" || id == "." || id == ".." || strings.TrimSpace(id) != id || !utf8.ValidString(id) ||
			utf8.RuneCountInString(
				id,
			) > 64 || strings.ContainsAny(id, "/\\") || strings.IndexFunc(id, unicode.IsControl) >= 0 {
			return errors.New("invalid tenant, project or prompt asset ID")
		}
	}
	if req.Alias != "" {
		if req.VersionNumber == 0 && req.Alias.Valid() {
			return nil
		}
	} else if req.VersionNumber > 0 {
		return nil
	}
	return errors.New("provide a positive version number or one of staging, preview and production")
}

// refreshAlias registers one background waiter per alias. The caller holds c.mu.
func (c *Client) refreshAlias(ctx context.Context, req ResolveRequest) {
	if _, refreshing := c.refreshing[req]; refreshing {
		return
	}
	done := make(chan struct{})
	c.refreshing[req] = done
	call := c.start(ctx, req)
	c.calls.Go(func() {
		defer func() {
			c.mu.Lock()
			delete(c.refreshing, req)
			close(done)
			c.mu.Unlock()
		}()
		<-call
	})
}

// start coalesces initial lookups and stale refreshes. Each caller may stop
// waiting independently, while the client owns the remote request lifetime.
func (c *Client) start(parent context.Context, req ResolveRequest) <-chan singleflight.Result {
	key := strings.Join(
		[]string{
			req.TenantID,
			req.ProjectID,
			req.AssetID,
			string(req.Alias),
			strconv.FormatInt(req.VersionNumber, 10),
		},
		"\x00",
	)
	return c.flights.DoChan(key, func() (any, error) {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return nil, ErrClientClosed
		}
		c.calls.Add(1)
		c.mu.Unlock()
		defer c.calls.Done()

		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), c.timeout)
		defer cancel()
		stop := context.AfterFunc(c.lifetime, cancel)
		defer stop()

		data, version, err := c.fetch(ctx, req)
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.closed {
			return nil, ErrClientClosed
		}
		if err == nil {
			c.remember(req, version, data)
		} else if req.Alias != "" && !canFallback(err) {
			// A definitive failure invalidates the previous alias. Outages preserve it.
			c.aliases.Remove(req)
		}
		return data, err
	})
}

func (c *Client) remember(req ResolveRequest, version ProjectVersion, data []byte) {
	versionRef := req
	versionRef.Alias, versionRef.VersionNumber = "", version.Number
	key := versionKey{tenantID: req.TenantID, projectID: req.ProjectID, uri: version.VersionURI}
	c.versions.Add(key, versionValue{request: versionRef, result: data})
	c.numberIndex[versionRef] = key
	if req.Alias != "" {
		c.aliases.Add(req, aliasValue{result: data, expires: time.Now().Add(c.ttl)})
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
	request := c.request().SetContext(ctx).SetHeader("Accept", "application/json").
		SetHeader(constants.HeaderTenantID, req.TenantID).
		SetPathParam("id", req.AssetID).
		SetResponseDoNotParse(true)
	if req.ProjectID != "" {
		request.SetHeader(constants.HeaderProjectID, req.ProjectID)
	}
	if req.Alias != "" {
		request.SetQueryParam("alias", string(req.Alias))
	} else {
		request.SetQueryParam("version", strconv.FormatInt(req.VersionNumber, 10))
	}
	if c.credential != "" {
		request.SetAuthToken(c.credential)
	}
	if id, ok := ctx.Value(constants.KeyRequestID).(string); ok && id != "" {
		request.SetHeader(constants.HeaderRequestID, id)
	}
	prop := otel.GetTextMapPropagator()
	if len(prop.Fields()) == 0 {
		prop = propagation.TraceContext{}
	}
	prop.Inject(ctx, propagation.HeaderCarrier(request.Header))
	response, err := request.Get("/v1/prompts/{id}/resolve")
	if err != nil || response == nil || response.RawResponse == nil {
		err = sdk.Complete(response, err)
		if err == nil {
			err = errors.New("Prompt Studio returned no HTTP response")
		}
		return nil, version, &unavailableError{cause: err}
	}
	raw := response.RawResponse
	defer raw.Body.Close()
	if raw.StatusCode != http.StatusOK {
		detail := sdk.DecodeError(raw.StatusCode, raw.Body)
		if detail.RequestID == "" {
			detail.RequestID = raw.Header.Get(constants.HeaderRequestID)
		}
		if detail.RequestID == "" {
			detail.RequestID = raw.Header.Get(legacyRequestIDHeader)
		}
		if raw.StatusCode >= 500 || raw.StatusCode == http.StatusTooManyRequests {
			return nil, version, &unavailableError{cause: detail}
		}
		return nil, version, detail
	}
	if err := sdk.Complete(response, nil); err != nil {
		return nil, version, err
	}
	const maxResponse = 1 << 20
	data, err := io.ReadAll(io.LimitReader(raw.Body, maxResponse+1))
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
	if err != nil ||
		version.AssetID != req.AssetID ||
		version.Kind != AssetKindPrompt ||
		version.PromptPayload == nil ||
		version.PromptPayload.SchemaVersion != promptspec.PromptSchemaVersion ||
		version.PromptPayload.TemplateSyntax != promptspec.TemplateSyntax ||
		version.Number < 1 ||
		(req.VersionNumber > 0 && req.VersionNumber != version.Number) ||
		version.VersionID == "" ||
		uri.VersionID != version.VersionID ||
		uri.ArtifactType != string(AssetKindPrompt) ||
		uri.TenantID != req.TenantID ||
		uri.ProjectID != req.ProjectID {
		return nil, version, errors.New("invalid or out-of-scope prompt resolution")
	}
	return data, version, nil
}
