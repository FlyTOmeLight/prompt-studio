package prompt

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/server-go/constants"

	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func tenantPeer(t *testing.T, onAccess ...func(tenantv1.CheckAccessRequest)) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/scope/resolve":
			req := decode[tenantv1.ResolveScopeRequest](t, r)
			switch req.APIKey {
			case "missing-scope-key":
				success(
					w,
					404,
					map[string]any{
						"error": map[string]string{
							"code":    "SCOPE_NOT_FOUND",
							"message": "Scope not found",
						},
					},
				)
				return
			case "unavailable-key":
				success(
					w,
					503,
					map[string]any{
						"error": map[string]string{
							"code":    promptv1.CodeInternalError,
							"message": "Unavailable",
						},
					},
				)
				return
			}
			actor := "writer"
			if req.APIKey == "denied-key" {
				actor = "denied"
			}
			if req.APIKey == "tenant-read-revoked-key" {
				actor = "tenant-read-revoked"
			}
			if req.APIKey == "admin-key" {
				actor = "admin"
			}
			success(w, 200, tenantv1.ResolveScopeResponse{
				TenantID: req.TenantID, ProjectID: req.ProjectID,
				UserID: actor, Principal: &tenantv1.Principal{ID: actor}, OwnershipState: "active",
			})
		case "/internal/v1/access/check":
			req := decode[tenantv1.CheckAccessRequest](t, r)
			for _, observe := range onAccess {
				observe(req)
			}
			success(w, 200, tenantv1.CheckAccessResponse{
				Allowed: req.UserID != "denied" &&
					(req.ProjectID != "" || req.UserID != "tenant-read-revoked") &&
					(req.ProjectID != "restricted" || req.UserID == "admin") &&
					(req.Action == tenantv1.AccessRead || req.UserID == "admin" ||
						(req.ProjectID != "" && req.Action == tenantv1.AccessWrite)),
				TenantID:  req.TenantID,
				ProjectID: req.ProjectID,
			})
		default:
			t.Errorf("unexpected tenant request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

type artifactPeer struct {
	t               *testing.T
	mu              sync.Mutex
	mux             *http.ServeMux
	assets          map[string]artifactv1.ArtifactResponse
	assetRequests   map[string]string
	drafts          map[string]artifactv1.DraftResponse
	versions        map[string][]artifactv1.VersionResponse
	versionRequests map[string]artifactv1.VersionResponse
	aliases         map[string]artifactv1.AliasResponse

	editOnPublish         string
	putMode               string
	putEntered, putResume chan struct{}
	aliasWrites           int
	aliasReads            int
	beforeRequest         func(*http.Request)
}

func newArtifactPeer(t *testing.T) (*artifactPeer, *httptest.Server) {
	t.Helper()
	p := &artifactPeer{
		t:               t,
		mux:             http.NewServeMux(),
		assets:          map[string]artifactv1.ArtifactResponse{},
		assetRequests:   map[string]string{},
		drafts:          map[string]artifactv1.DraftResponse{},
		versions:        map[string][]artifactv1.VersionResponse{},
		versionRequests: map[string]artifactv1.VersionResponse{},
		aliases:         map[string]artifactv1.AliasResponse{},
	}
	p.mux.HandleFunc("POST /v1/artifacts", p.createAsset)
	p.mux.HandleFunc("GET /v1/artifacts/{id}", p.getAsset)
	p.mux.HandleFunc("POST /v1/artifacts/{id}/archive", p.archive)
	p.mux.HandleFunc("POST /v1/artifacts/{id}/drafts", p.createDraft)
	p.mux.HandleFunc("GET /v1/artifacts/{id}/drafts", p.listDrafts)
	p.mux.HandleFunc("GET /v1/artifacts/{id}/drafts/{draft}", p.getDraft)
	p.mux.HandleFunc("PUT /v1/artifacts/{id}/drafts/{draft}", p.updateDraft)
	p.mux.HandleFunc("DELETE /v1/artifacts/{id}/drafts/{draft}", p.deleteDraft)
	p.mux.HandleFunc("POST /v1/artifacts/{id}/versions", p.publish)
	p.mux.HandleFunc("GET /v1/artifacts/{id}/versions", p.listVersions)
	p.mux.HandleFunc("GET /v1/artifacts/{id}/versions/{version}", p.getVersion)
	p.mux.HandleFunc("PUT /v1/artifacts/{id}/aliases/{alias}", p.putAlias)
	p.mux.HandleFunc("GET /v1/artifacts/{id}/aliases/{alias}", p.getAlias)
	p.mux.HandleFunc("POST /v1/resolve", p.resolve)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project := r.Header.Get(constants.HeaderProjectID)
		if r.Header.Get(constants.HeaderAuthorization) != "Bearer artifact-peer-key" ||
			r.Header.Get(constants.HeaderTenantID) != "tenant" ||
			r.Header.Get(constants.HeaderImpersonateProjectID) != project ||
			r.Header.Get(constants.HeaderImpersonateUserID) == "" {
			t.Errorf("unverified artifact request %s %s", r.Method, r.URL.Path)
		}
		p.mu.Lock()
		before := p.beforeRequest
		correctScope := true
		if path, ok := strings.CutPrefix(r.URL.Path, "/v1/artifacts/"); ok {
			id, _, _ := strings.Cut(path, "/")
			if asset, exists := p.assets[id]; exists {
				correctScope = sameProject(asset.ProjectID, project)
			}
		}
		p.mu.Unlock()
		if !correctScope {
			t.Errorf("cross-scope artifact request %s %s", r.Method, r.URL.Path)
			upstreamError(w, 403, artifactv1.CodeScopeMismatch)
			return
		}
		if before != nil {
			before(r)
		}
		p.mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return p, server
}

func decode[T any](t *testing.T, r *http.Request) T {
	var value T
	if err := json.NewDecoder(r.Body).Decode(&value); err != nil {
		t.Errorf("decode %s: %v", r.URL.Path, err)
	}
	return value
}

func success(w http.ResponseWriter, status int, value any) {
	w.Header().Set(constants.HeaderContentType, "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func upstreamError(w http.ResponseWriter, status int, code string) {
	success(w, status, map[string]any{"code": code, "message": code, "statusCode": status})
}

func (p *artifactPeer) createAsset(w http.ResponseWriter, r *http.Request) {
	req := decode[artifactv1.CreateArtifactRequest](p.t, r)
	if req.VersionScheme != artifactv1.VersionSchemeInteger || len(req.RequestKey) != 64 ||
		req.Name == "" || req.Name[0] < 'a' || req.Name[0] > 'f' ||
		!sameProject(req.ProjectID, r.Header.Get(constants.HeaderProjectID)) {
		p.t.Errorf("invalid create request %+v", req)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if id := p.assetRequests[req.RequestKey]; id != "" {
		a := p.assets[id]
		if a.Name != req.Name || a.Type != req.Type ||
			!sameProject(a.ProjectID, r.Header.Get(constants.HeaderProjectID)) {
			upstreamError(w, 409, artifactv1.CodeIdempotentParameterMismatch)
			return
		}
		success(w, 200, a)
		return
	}
	id := "artifact-" + strconv.Itoa(len(p.assets)+1)
	a := artifactv1.ArtifactResponse{
		ID: id, TenantID: "tenant", ProjectID: req.ProjectID, Type: req.Type,
		Name: req.Name, State: artifactv1.ArtifactActive, VersionScheme: req.VersionScheme,
	}
	a.ArtifactURI = "artifact://tenant"
	if a.ProjectID != nil {
		a.ArtifactURI += "/projects/" + *a.ProjectID
	}
	a.ArtifactURI += "/artifacts/" + a.Type + "/" + id
	p.assets[id] = a
	p.assetRequests[req.RequestKey] = id
	success(w, 201, a)
}

func (p *artifactPeer) archive(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id := r.PathValue("id")
	a := p.assets[id]
	a.State, a.UpdatedAt = artifactv1.ArtifactArchived, time.Now().UTC()
	p.assets[id] = a
	success(w, 200, a)
}

func (p *artifactPeer) getAsset(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, ok := p.assets[r.PathValue("id")]
	if !ok {
		upstreamError(w, 404, artifactv1.CodeResourceNotFound)
		return
	}
	success(w, 200, a)
}

func (p *artifactPeer) createDraft(w http.ResponseWriter, r *http.Request) {
	req := decode[artifactv1.CreateDraftRequest](p.t, r)
	if req.SourceVersionID != nil || req.RequestKey == "" {
		p.t.Error("draft creation requires inline source and request key")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	id := "draft-" + strconv.Itoa(len(p.drafts)+1)
	draft := artifactv1.DraftResponse{DraftSummary: artifactv1.DraftSummary{
		DraftIdentity: artifactv1.DraftIdentity{
			ID:         id,
			ArtifactID: r.PathValue("id"),
		},
		Revision:  1,
		UpdatedAt: time.Now().UTC(),
	}, Payload: req.Payload, Annotations: req.Annotations}
	p.drafts[id] = draft
	success(w, 201, draft)
}

func (p *artifactPeer) listDrafts(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	result := artifactv1.ListDraftsResponse{Items: []artifactv1.DraftSummary{}}
	for _, draft := range p.drafts {
		if draft.ArtifactID == r.PathValue("id") {
			result.Items = append(result.Items, draft.DraftSummary)
		}
	}
	success(w, 200, result)
}

func (p *artifactPeer) getDraft(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.drafts[r.PathValue("draft")]
	if !ok || d.ArtifactID != r.PathValue("id") {
		upstreamError(w, 404, "DraftNotFound")
		return
	}
	success(w, 200, d)
}

func (p *artifactPeer) updateDraft(w http.ResponseWriter, r *http.Request) {
	req := decode[artifactv1.UpdateDraftRequest](p.t, r)
	if req.RequestKey == "" || req.Files == nil {
		p.t.Error("update discarded request key or files")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	id := r.PathValue("draft")
	d := p.drafts[id]
	if req.ExpectedRevision == nil || *req.ExpectedRevision != d.Revision {
		upstreamError(w, 409, artifactv1.CodeRevisionConflict)
		return
	}
	d.Revision++
	d.Payload, d.Annotations = req.Payload, req.Annotations
	d.UpdatedAt = time.Now().UTC()
	p.drafts[id] = d
	success(w, 200, artifactv1.UpdateDraftResponse{AppliedRevision: d.Revision, Draft: d})
}

func (p *artifactPeer) deleteDraft(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id := r.PathValue("draft")
	d, ok := p.drafts[id]
	if !ok {
		upstreamError(w, 404, "DraftNotFound")
		return
	}
	if r.URL.Query().Get("expectedRevision") != strconv.FormatInt(d.Revision, 10) {
		upstreamError(w, 409, artifactv1.CodeRevisionConflict)
		return
	}
	delete(p.drafts, id)
	w.WriteHeader(204)
}

func (p *artifactPeer) publish(w http.ResponseWriter, r *http.Request) {
	req := decode[artifactv1.CreateVersionRequest](p.t, r)
	if req.DraftID != nil || req.ExpectedDraftRevision != nil || !req.Protected || len(req.Payload) == 0 ||
		len(req.RequestKey) != 64 {
		p.t.Error("publication must contain only the protected compiled payload and stable key")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.assets[r.PathValue("id")]
	if previous, ok := p.versionRequests[req.RequestKey]; ok {
		if string(previous.Annotations) != string(req.Annotations) ||
			string(previous.Payload) != string(req.Payload) {
			upstreamError(w, 409, artifactv1.CodeIdempotentParameterMismatch)
			return
		}
		success(w, 200, previous)
		return
	}
	number := int64(len(p.versions[a.ID]) + 1)
	id := fmt.Sprintf("v%d", number)
	v := artifactv1.VersionResponse{
		VersionIdentity: artifactv1.VersionIdentity{
			ID: id, ArtifactID: a.ID, Version: id,
			Sequence: number, VersionURI: a.ArtifactURI + "/versions/" + id,
		},
		Payload:     req.Payload,
		Annotations: req.Annotations,
		Protected:   req.Protected,
		State:       artifactv1.VersionReady,
		CreatedBy:   "writer",
		PublishedAt: time.Now().UTC(),
	}
	p.versions[a.ID] = append(p.versions[a.ID], v)
	p.versionRequests[req.RequestKey] = v
	if draft, ok := p.drafts[p.editOnPublish]; ok {
		draft.Revision++
		p.drafts[p.editOnPublish] = draft
		p.editOnPublish = ""
	}
	success(w, 201, v)
}

func (p *artifactPeer) listVersions(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := artifactv1.ListVersionsResponse{Items: []artifactv1.VersionResponse{}}
	for _, v := range slices.Backward(p.versions[r.PathValue("id")]) {
		if n := r.URL.Query().Get("number"); n == "" || n == strconv.FormatInt(v.Sequence, 10) {
			out.Items = append(out.Items, v)
		}
	}
	success(w, 200, out)
}

func (p *artifactPeer) getVersion(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, v := range p.versions[r.PathValue("id")] {
		if v.ID == r.PathValue("version") {
			success(w, 200, v)
			return
		}
	}
	upstreamError(w, 404, "VersionNotFound")
}

func (p *artifactPeer) putAlias(w http.ResponseWriter, r *http.Request) {
	req := decode[artifactv1.PutAliasRequest](p.t, r)
	p.mu.Lock()
	mode, entered, resume := p.putMode, p.putEntered, p.putResume
	p.aliasWrites++
	p.mu.Unlock()
	if entered != nil {
		close(entered)
		select {
		case <-resume:
		case <-r.Context().Done():
			return
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	asset, name := r.PathValue("id"), r.PathValue("alias")
	key := asset + "/" + name
	result := p.aliases[key]
	if mode == "conflict" || req.ExpectedRevision == nil || *req.ExpectedRevision != result.Revision {
		upstreamError(w, 409, artifactv1.CodeRevisionConflict)
		return
	}
	if mode == "not-applied" {
		upstreamError(w, 503, artifactv1.CodeOperationOutcomeUnknown)
		return
	}
	for _, v := range p.versions[asset] {
		if v.ID != req.VersionID {
			continue
		}
		result = artifactv1.AliasResponse{
			ArtifactID: asset,
			Name:       name,
			Revision:   result.Revision + 1,
			Target:     &v.VersionIdentity,
		}
		if mode == "jumped" {
			result.Revision++
		}
		p.aliases[key] = result
		if mode == "" {
			success(w, 200, result)
		} else {
			upstreamError(w, 503, artifactv1.CodeOperationOutcomeUnknown)
		}
		return
	}
	upstreamError(w, 404, "VersionNotFound")
}

func (p *artifactPeer) getAlias(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("includeDeleted") != "true" {
		p.t.Error("alias lookup omitted deleted revisions")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.aliasReads++
	alias, ok := p.aliases[r.PathValue("id")+"/"+r.PathValue("alias")]
	if !ok {
		upstreamError(w, 404, "AliasNotFound")
		return
	}
	success(w, 200, alias)
}

func (p *artifactPeer) resolve(w http.ResponseWriter, r *http.Request) {
	req := decode[artifactv1.ResolveRequest](p.t, r)
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, a := range p.assets {
		suffix, ok := strings.CutPrefix(req.URI, a.ArtifactURI+"/")
		if !ok {
			continue
		}
		if !sameProject(a.ProjectID, r.Header.Get(constants.HeaderProjectID)) {
			p.t.Error("cross-project reference reached upstream")
			upstreamError(w, 403, artifactv1.CodeScopeMismatch)
			return
		}
		var idToFind string
		if alias, ok := strings.CutPrefix(suffix, "aliases/"); ok {
			if a := p.aliases[id+"/"+alias]; a.Target != nil {
				idToFind = a.Target.ID
			}
		} else {
			idToFind, _ = strings.CutPrefix(suffix, "versions/")
		}
		for _, v := range p.versions[id] {
			if v.ID == idToFind {
				success(w, 200, artifactv1.ResolveResponse{Artifact: a, Version: &v})
				return
			}
		}
	}
	upstreamError(w, 404, artifactv1.CodeResourceNotFound)
}
