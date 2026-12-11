package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/server-go/constants"
)

func TestArtifactCreateSharedScopes(t *testing.T) {
	for _, project := range []string{"project", ""} {
		name := "project"
		if project == "" {
			name = "tenant"
		}
		t.Run(name, func(t *testing.T) {
			id := ArtifactIdentity{
				TenantID:  "tenant",
				ProjectID: project,
				ActorID:   "actor",
				RequestID: "req-123",
			}
			artifact := newTestArtifact(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
				checkIdentityHeaders(t, r, id)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/artifacts" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				var request artifactv1.CreateArtifactRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if request.RequestKey != "test-request-key" ||
					request.VersionScheme != artifactv1.VersionSchemeInteger {
					t.Errorf("unexpected body %+v", request)
				}
				_, _ = fmt.Fprint(w, `{"id":"artifact-1"}`)
			})
			response, err := artifact.CreateArtifact(t.Context(), id, &artifactv1.CreateArtifactRequest{
				RequestKey:    "test-request-key",
				Type:          "prompt",
				Name:          "test",
				VersionScheme: artifactv1.VersionSchemeInteger,
			})
			if err != nil || response == nil || response.ID != "artifact-1" {
				t.Fatalf("response = %+v, error = %v", response, err)
			}
		})
	}
}

func TestArtifactPutAlias(t *testing.T) {
	id := ArtifactIdentity{TenantID: "tenant", ProjectID: "project", ActorID: "actor", RequestID: "req-123"}
	path := artifactv1.AliasPath{
		ArtifactPath: artifactv1.ArtifactPath{ArtifactID: "artifact-1"},
		Name:         "production",
	}
	for _, unknown := range []bool{false, true} {
		name := "compare and swap"
		if unknown {
			name = "operation outcome unknown"
		}
		t.Run(name, func(t *testing.T) {
			artifact := newTestArtifact(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
				checkIdentityHeaders(t, r, id)
				if r.Method != http.MethodPut ||
					r.URL.Path != "/v1/artifacts/artifact-1/aliases/production" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				var request artifactv1.PutAliasRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if request.VersionID != "version-2" || request.ExpectedRevision == nil ||
					*request.ExpectedRevision != 0 {
					t.Errorf("unexpected body %+v", request)
				}
				if unknown {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = fmt.Fprint(
						w,
						`{"code":"OperationOutcomeUnknown","message":"reconcile alias","requestId":"artifact-req"}`,
					)
					return
				}
				_, _ = fmt.Fprint(w, `{"name":"production","revision":1,"target":{"id":"version-2"}}`)
			})
			revision := int64(0)
			response, err := artifact.PutAlias(t.Context(), id, &artifactv1.PutAliasRequest{
				AliasPath: path, VersionID: "version-2", ExpectedRevision: &revision,
			})
			if unknown {
				var detail *artifactv1.ErrorResponse
				if !IsOperationOutcomeUnknown(err) || !errors.As(err, &detail) ||
					detail.Status != http.StatusServiceUnavailable || detail.RequestID != "artifact-req" {
					t.Fatalf("unknown outcome metadata lost: %v", err)
				}
				return
			}
			if err != nil || response == nil || response.Revision != 1 || response.Target == nil ||
				response.Target.ID != "version-2" {
				t.Fatalf("response = %+v, error = %v", response, err)
			}
		})
	}
}

func TestArtifactGetAliasOnlyMapsAliasNotFound(t *testing.T) {
	id := ArtifactIdentity{TenantID: "tenant", ActorID: "actor", RequestID: "req-123"}
	for _, tc := range []struct {
		code   string
		status int
		mapped bool
	}{
		{code: "AliasNotFound", status: 404, mapped: true},
		{code: "ArtifactNotFound", status: 404},
		{code: "AliasNotFound", status: 503},
	} {
		t.Run(fmt.Sprintf("%d %s", tc.status, tc.code), func(t *testing.T) {
			artifact := newTestArtifact(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
				checkIdentityHeaders(t, r, id)
				if r.Method != http.MethodGet ||
					r.URL.Path != "/v1/artifacts/artifact-1/aliases/staging" ||
					r.URL.Query().Get("includeDeleted") != "true" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).
					Encode(artifactv1.ErrorResponse{Code: tc.code, Message: "not present", RequestID: "artifact-req"})
			})
			_, err := artifact.GetAlias(t.Context(), id, &artifactv1.GetAliasRequest{
				AliasPath: artifactv1.AliasPath{
					ArtifactPath: artifactv1.ArtifactPath{ArtifactID: "artifact-1"},
					Name:         "staging",
				},
				IncludeDeleted: true,
			})
			var notFound *ErrAliasNotFound
			var detail *artifactv1.ErrorResponse
			if errors.As(err, &notFound) != tc.mapped || !errors.As(err, &detail) ||
				detail.Status != tc.status || detail.Code != tc.code || detail.RequestID != "artifact-req" {
				t.Fatalf("unexpected error %#v, detail %#v", err, detail)
			}
		})
	}
}

func TestArtifactPutAliasDeadline(t *testing.T) {
	artifact := newTestArtifact(t, 50*time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
			t.Error("alias request did not honor its timeout")
		}
	})
	_, err := artifact.PutAlias(
		t.Context(),
		ArtifactIdentity{TenantID: "tenant", ActorID: "actor"},
		&artifactv1.PutAliasRequest{
			AliasPath: artifactv1.AliasPath{
				ArtifactPath: artifactv1.ArtifactPath{ArtifactID: "artifact-1"},
				Name:         "staging",
			},
			VersionID: "version-1",
		},
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline exceeded", err)
	}
}

func newTestArtifact(t *testing.T, putAliasTimeout time.Duration, handler http.HandlerFunc) *Artifact {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := NewArtifact(
		ArtifactConfig{Endpoint: server.URL, ServiceAPIKey: "service-key", PutAliasTimeout: putAliasTimeout},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func checkIdentityHeaders(t *testing.T, r *http.Request, id ArtifactIdentity) {
	t.Helper()
	for header, expected := range map[string]string{
		"Authorization":                      "Bearer service-key",
		"X-Request-ID":                       id.RequestID,
		constants.HeaderTenantID:             id.TenantID,
		constants.HeaderProjectID:            id.ProjectID,
		constants.HeaderImpersonateUserID:    id.ActorID,
		constants.HeaderImpersonateTenantID:  id.TenantID,
		constants.HeaderImpersonateProjectID: id.ProjectID,
		"X-Resource-User-ID":                 "",
	} {
		if got := r.Header.Get(
			header,
		); got != expected ||
			(expected == "" && len(r.Header.Values(header)) != 0) {
			t.Errorf("header %s = %q, want %q", header, got, expected)
		}
	}
}
