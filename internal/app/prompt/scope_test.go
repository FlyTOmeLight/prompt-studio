package prompt

import (
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func TestTenantScopeHTTPWorkflow(t *testing.T) {
	database := testDatabase(t)
	peer, upstream := newArtifactPeer(t)
	artifact, err := client.NewArtifact(client.ArtifactConfig{
		Endpoint: upstream.URL, ServiceAPIKey: "artifact-peer-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = artifact.Close() })
	var projectChecks, restrictedChecks atomic.Int32
	service, router := testRouter(t, database, artifact, func(req tenantv1.CheckAccessRequest) {
		if req.UserID == "writer" && req.Action == tenantv1.AccessRead {
			switch req.ProjectID {
			case "project":
				projectChecks.Add(1)
			case "restricted":
				restrictedChecks.Add(1)
			}
		}
	})
	admin := func(project, method, path, key string, data any) *httptest.ResponseRecorder {
		return requestScopedHTTP(router, method, path, "admin-key", key, project, data)
	}
	read := func(project, path string) *httptest.ResponseRecorder {
		return requestScopedHTTP(router, "GET", path, "writer-key", "", project, nil)
	}
	promptInput := map[string]any{
		"kind":             promptv1.AssetKindPrompt,
		"name":             "Support",
		"promptType":       promptspec.TypeText,
		"prodRequireAdmin": true,
	}
	expectAuthCode(
		t,
		requestScopedHTTP(router, "POST", assetsPath, "writer-key", "create", "", promptInput),
		403,
		promptv1.CodeAccessDenied,
	)
	tenantPrompt := expect[promptv1.AssetResponse](t, admin("", "POST", assetsPath, "create", promptInput), 201)
	projectPrompt := expect[promptv1.AssetResponse](
		t,
		admin("project", "POST", assetsPath, "create", promptInput),
		201,
	)
	restrictedPrompt := expect[promptv1.AssetResponse](
		t,
		admin("restricted", "POST", assetsPath, "create", promptInput),
		201,
	)
	if tenantPrompt.ID == projectPrompt.ID || projectPrompt.ID == restrictedPrompt.ID ||
		tenantPrompt.ProjectID != nil ||
		!strings.HasPrefix(tenantPrompt.ArtifactURI, "artifact://tenant/artifacts/prompt/") {
		t.Fatalf("unexpected asset scopes: %+v, %+v, %+v", tenantPrompt, projectPrompt, restrictedPrompt)
	}
	expectCode(t, admin("", "POST", assetsPath, "duplicate", promptInput), 409, promptv1.CodeResourceAlreadyExists)
	expectCode(
		t,
		admin("project", "GET", assetsPath+"/"+tenantPrompt.ID.String(), "", nil),
		404,
		promptv1.CodeResourceNotFound,
	)
	expectCode(
		t,
		admin("", "GET", assetsPath+"/"+projectPrompt.ID.String(), "", nil),
		404,
		promptv1.CodeResourceNotFound,
	)
	expectCode(
		t,
		admin(
			"project",
			"PATCH",
			assetsPath+"/"+tenantPrompt.ID.String(),
			"",
			map[string]string{"name": "outside"},
		),
		404,
		promptv1.CodeResourceNotFound,
	)
	expectCode(
		t,
		admin("", "POST", assetsPath+"/"+projectPrompt.ID.String()+"/archive", "outside", nil),
		404,
		promptv1.CodeResourceNotFound,
	)

	publishSnippet := func(project string) (string, string) {
		t.Helper()
		a := expect[promptv1.AssetResponse](t, admin(project, "POST", assetsPath, "new-snippet",
			map[string]string{"kind": string(promptv1.AssetKindSnippet), "name": "Rules"}), 201)
		path := assetsPath + "/" + a.ID.String()
		v := expect[promptv1.PublishVersionResponse](t, admin(
			project,
			"POST",
			path+"/versions",
			"publish",
			map[string]any{
				"snippetSource": map[string]string{"category": "style", "content": "Be concise."},
			},
		), 201)
		return path, v.Version.VersionURI
	}
	sharedPath, sharedURI := publishSnippet("")
	_, projectURI := publishSnippet("project")
	expectCode(t, read("project", sharedPath), 404, promptv1.CodeResourceNotFound)

	source := func(uri string) map[string]any {
		return map[string]any{"promptSource": map[string]any{
			"body":            map[string]string{"template": "{{> rules}} Begin."},
			"variablesSchema": map[string]any{"type": "object", "properties": map[string]any{}},
			"snippets":        map[string]any{"rules": map[string]string{"artifactURI": uri}},
		}}
	}
	tenantPath := assetsPath + "/" + tenantPrompt.ID.String()
	for _, input := range []map[string]any{source(projectURI), source(strings.Replace(sharedURI, "artifact://tenant/", "artifact://other/", 1))} {
		expectCode(
			t,
			admin("", "POST", tenantPath+"/drafts", "bad-ref", input),
			400,
			promptv1.CodeSnippetReferenceInvalid,
		)
		expectCode(
			t,
			admin("", "POST", tenantPath+"/versions", "bad-ref", input),
			400,
			promptv1.CodeSnippetReferenceInvalid,
		)
	}

	projectPath := assetsPath + "/" + projectPrompt.ID.String()
	expectCode(t, requestScopedHTTP(router, "POST", projectPath+"/versions", "tenant-read-revoked-key",
		"publish-denied", "project", source(sharedURI)), 403, promptv1.CodeSnippetAccessDenied)
	for project, path := range map[string]string{
		"": tenantPath, "project": projectPath, "restricted": assetsPath + "/" + restrictedPrompt.ID.String(),
	} {
		draft := expect[promptv1.DraftResponse](
			t,
			admin(project, "POST", path+"/drafts", "draft", source(sharedURI)),
			201,
		)
		published := expect[promptv1.PublishVersionResponse](
			t,
			admin(project, "POST", path+"/versions", "publish",
				map[string]any{"draftID": draft.DraftID, "expectedDraftRevision": draft.Revision}),
			201,
		)
		if published.Version.PromptPayload.CompiledTemplate != "Be concise. Begin." {
			t.Fatalf("shared snippet did not compile for %q: %+v", project, published.Version)
		}
		a := expect[promptv1.AssetResponse](t, admin(project, "GET", path, "", nil), 200)
		if a.LatestVersion != 1 {
			t.Fatalf("version projection for %q: %+v", project, a)
		}
	}
	// A second visible host verifies that project access is checked once and
	// that aliases are read in the host scope even without a local release audit.
	otherInput := map[string]string{
		"kind":       string(promptv1.AssetKindPrompt),
		"name":       "Another",
		"promptType": string(promptspec.TypeText),
	}
	other := expect[promptv1.AssetResponse](t, admin("project", "POST", assetsPath, "another", otherInput), 201)
	otherVersion := expect[promptv1.PublishVersionResponse](t, admin("project", "POST",
		assetsPath+"/"+other.ID.String()+"/versions", "publish", source(sharedURI)), 201)
	peer.mu.Lock()
	peer.aliases[other.ArtifactID+"/"+string(promptv1.AliasPreview)] = artifactv1.AliasResponse{
		ArtifactID: other.ArtifactID, Name: string(promptv1.AliasPreview), Revision: 1,
		Target: &artifactv1.VersionIdentity{
			ArtifactID: other.ArtifactID, ID: otherVersion.Version.VersionID,
			Sequence: otherVersion.Version.Number, VersionURI: otherVersion.Version.VersionURI,
		},
	}
	peer.mu.Unlock()

	target := map[string]int{"targetVersion": 1}
	promote := testReleasePath("", promptv1.AliasProduction, promptv1.ReleaseActionPromote)
	expect[promptv1.ReleaseAudit](t, admin("project", "POST", projectPath+promote, "promote", target), 200)
	peer.mu.Lock()
	peer.putMode = "applied"
	peer.mu.Unlock()
	expectCode(t, admin("", "POST", tenantPath+promote, "promote", target), 503, promptv1.CodeReleaseOutcomeUnknown)
	if err := database.Model(&table.PromptReleaseAudit{}).
		Where("tenant_id = ? AND project_id = '' AND asset_id = ? AND status = ?", "tenant", tenantPrompt.ID, promptv1.ReleaseStatusPending).
		Update("lease_until", gorm.Expr("NOW() - INTERVAL '1 second'")).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.ReconcileExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	audit := expect[promptv1.ReleaseAudit](t, admin("", "POST", tenantPath+promote, "promote", target), 200)
	if audit.Status != promptv1.ReleaseStatusSucceeded || audit.ProjectID != "" || audit.ToAliasRevision == nil ||
		*audit.ToAliasRevision != 1 {
		t.Fatalf("tenant release audit: %+v", audit)
	}

	before := projectChecks.Load()
	dependents := expect[promptv1.DependentsResponse](t, read("", sharedPath+"/dependents"), 200)
	if projectChecks.Load()-before != 1 || restrictedChecks.Load() != 1 || len(dependents.ActiveItems) != 3 ||
		len(dependents.HistoricalItems) != 0 {
		t.Fatalf("unexpected dependents or permission checks: %+v, project=%d restricted=%d",
			dependents, projectChecks.Load()-before, restrictedChecks.Load())
	}
	want := map[uuid.UUID]struct {
		project string
		alias   promptv1.ReleaseAlias
	}{
		tenantPrompt.ID:  {project: "", alias: promptv1.AliasProduction},
		projectPrompt.ID: {project: "project", alias: promptv1.AliasProduction},
		other.ID:         {project: "project", alias: promptv1.AliasPreview},
	}
	for _, item := range dependents.ActiveItems {
		expected, ok := want[item.PromptAssetID]
		if !ok || item.ProjectID != expected.project ||
			!slices.Equal(item.Aliases, []promptv1.ReleaseAlias{expected.alias}) {
			t.Fatalf("unexpected dependent %+v", item)
		}
		delete(want, item.PromptAssetID)
	}
	if len(want) != 0 {
		t.Fatalf("missing dependents: %+v", want)
	}
	list := expect[promptv1.ListAssetsResponse](
		t,
		read("", assetsPath+"?kind="+string(promptv1.AssetKindPrompt)),
		200,
	)
	if len(list.Items) != 1 || list.Items[0].ID != tenantPrompt.ID {
		t.Fatalf("tenant list included project assets: %+v", list)
	}

	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	sdk, err := promptv1.NewClient(promptv1.ClientConfig{Endpoint: server.URL, Token: "writer-key"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdk.Close() })
	for project, asset := range map[string]promptv1.AssetResponse{"": tenantPrompt, "project": projectPrompt} {
		resolved, err := sdk.Resolve(t.Context(), promptv1.ResolveRequest{
			TenantID:  "tenant",
			ProjectID: project,
			AssetID:   asset.ID.String(),
			Alias:     promptv1.AliasProduction,
		})
		if err != nil || resolved.VersionURI != asset.ArtifactURI+"/versions/v1" {
			t.Fatalf("resolve %q: %+v, %v", project, resolved, err)
		}
	}
	archived := expect[promptv1.AssetResponse](t, admin("", "POST", tenantPath+"/archive", "archive", nil), 200)
	if archived.ArchivedAt == nil {
		t.Fatal("tenant archival did not propagate")
	}
	expectCode(
		t,
		admin("", "POST", tenantPath+"/versions", "after-archive", source(sharedURI)),
		409,
		promptv1.CodeArtifactArchived,
	)
}
