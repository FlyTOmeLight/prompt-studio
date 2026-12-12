package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	av1 "github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/server-go/constants"
)

func TestArtifact(t *testing.T) {
	for _, cfg := range []ArtifactConfig{
		{Endpoint: "invalid", ServiceAPIKey: "key"},
		{Endpoint: "https://peer", ServiceAPIKey: " key"},
		{Endpoint: "https://peer", ServiceAPIKey: "key", PutAliasTimeout: ReleaseLeaseDuration},
	} {
		if cfg.Validate() == nil {
			t.Error("invalid config accepted")
		}
	}
	hdrs := [5]string{
		constants.HeaderTenantID, constants.HeaderProjectID,
		constants.HeaderImpersonateUserID, "Authorization", "X-Request-ID",
	}
	vals := [5]string{"t", "p", "actor", "Bearer key", "req"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i, h := range hdrs {
			if r.Header.Get(h) != vals[i] {
				t.Errorf("bad %s", h)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/timeout"):
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		case r.Method == http.MethodGet:
			http.Error(w, `{"code":"AliasNotFound"}`, 404)
		default:
			http.Error(w, `{"code":"OperationOutcomeUnknown"}`, 503)
		}
	}))
	defer srv.Close()
	cfg := ArtifactConfig{
		Endpoint: srv.URL, ServiceAPIKey: "key",
		Timeout: 2 * time.Second, PutAliasTimeout: 20 * time.Millisecond,
	}
	c, err := NewArtifact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	id := ArtifactIdentity{TenantID: "t", ProjectID: "p", ActorID: "actor", RequestID: "req"}
	ctx := c.WithIdentity(t.Context(), id)
	p := av1.AliasPath{ArtifactPath: av1.ArtifactPath{ArtifactID: "a"}, Name: "production"}
	_, miss := c.GetAlias(ctx, &av1.GetAliasRequest{AliasPath: p})
	req := &av1.PutAliasRequest{AliasPath: p, VersionID: "v", ExpectedRevision: new(int64)}
	_, unk := c.PutAlias(ctx, req)
	req.Name = "timeout"
	st := time.Now()
	_, dl := c.PutAlias(ctx, req)
	if !errors.As(miss, new(*ErrAliasNotFound)) || !IsOperationOutcomeUnknown(unk) ||
		!errors.Is(dl, context.DeadlineExceeded) || time.Since(st) > time.Second {
		t.Fatalf("miss=%v unk=%v dl=%v", miss, unk, dl)
	}
}
