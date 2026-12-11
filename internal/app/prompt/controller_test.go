package prompt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/constants"
	"github.com/FlyTOmeLight/server-go/db"
	_ "github.com/FlyTOmeLight/server-go/db/postgres"
	servermiddleware "github.com/FlyTOmeLight/server-go/middleware"
	core "github.com/FlyTOmeLight/server-go/pkg"
	"github.com/google/uuid"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/schema"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

const assetsPath = "/v1/prompts"

func testReleasePath(assetPath string, alias promptv1.ReleaseAlias, action promptv1.ReleaseAction) string {
	return assetPath + "/aliases/" + string(alias) + "/" + string(action)
}

func testDatabase(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("PROMPT_STUDIO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PROMPT_STUDIO_TEST_DATABASE_URL for the PostgreSQL HTTP integration tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	open := func(dsn string) *gorm.DB {
		database, err := db.NewDB(ctx, &db.Config{Driver: db.DriverPostgreSQL, DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		database.Logger = gormlogger.Default.LogMode(gormlogger.Silent)
		pool, err := database.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pool.Close() })
		return database
	}
	admin := open(dsn)
	name := "ps_m1_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := admin.WithContext(ctx).Exec("CREATE SCHEMA " + name).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Exec("DROP SCHEMA " + name + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := address.Query()
	query.Set("search_path", name)
	address.RawQuery = query.Encode()
	database := open(address.String())
	if err := schema.Init(ctx, database); err != nil {
		t.Fatal(err)
	}
	return database
}

func testRouter(
	t *testing.T, database *gorm.DB, artifact *client.Artifact, onAccess ...func(tenantv1.CheckAccessRequest),
) (*Service, *core.Engine) {
	t.Helper()
	core.SetMode(core.TestMode)
	peer := tenantPeer(t, onAccess...)
	tenant, err := tenantv1.New(
		tenantv1.Config{Endpoint: peer.URL, ServiceAPIKey: strings.Repeat("t", 32), Timeout: time.Second},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tenant.Close() })
	router := core.NewEngine()
	application := NewService(database, tenant, artifact)
	router.Use(servermiddleware.RequestID())
	NewController(application).RegisterRoutes(router.Group(""))
	return application, router
}

func requestHTTP(router http.Handler, method, path, token, key string, data any) *httptest.ResponseRecorder {
	return requestScopedHTTP(router, method, path, token, key, "project", data)
}

func requestScopedHTTP(
	router http.Handler,
	method, path, token, key, project string,
	data any,
) *httptest.ResponseRecorder {
	var body []byte
	if data != nil {
		body, _ = json.Marshal(data)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if token != "" {
		req.Header.Set(constants.HeaderAuthorization, "Bearer "+token)
	}
	if key != "" {
		req.Header.Set(promptv1.HeaderIdempotencyKey, key)
	}
	req.Header.Set(constants.HeaderTenantID, "tenant")
	if project != "" {
		req.Header.Set(constants.HeaderProjectID, project)
	}
	req.Header.Set(constants.HeaderContentType, "application/json")
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	return resp
}

func expect[T any](t *testing.T, rec *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var out T
	if rec.Code != status {
		t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body.String())
	}
	if status != 204 && json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("invalid response %s", rec.Body)
	}
	return out
}

type testErrorResponse struct {
	promptv1.ErrorResponse
	Details map[string]any `json:"details"`
}

func expectCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) testErrorResponse {
	t.Helper()
	parsed := expect[testErrorResponse](t, rec, status)
	if parsed.Code != code || parsed.RequestID == "" || parsed.StatusCode != status {
		t.Fatalf("unexpected error: %+v", parsed)
	}
	return parsed
}

func expectAuthCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	output := expect[struct {
		promptv1.ErrorResponse
		Legacy json.RawMessage `json:"error"`
	}](t, rec, status)
	if len(output.Legacy) != 0 || output.RequestID == "" || output.StatusCode != status {
		t.Fatalf("expected flat apierr authorization response, got: %s", rec.Body)
	}
	if output.Code != code || output.Message == "" {
		t.Fatalf("unexpected authorization error: %s", rec.Body)
	}
}

func TestM1RoutesAuthenticateBeforeBusiness(t *testing.T) {
	_, router := testRouter(t, nil, nil)
	a := assetsPath + "/aa278721-9bb2-4bda-b431-86d5a8d9045e"
	for _, tc := range []struct{ method, path string }{
		{method: "POST", path: assetsPath},
		{method: "GET", path: assetsPath},
		{method: "GET", path: a},
		{method: "PATCH", path: a},
		{method: "POST", path: a + "/archive"},
		{method: "GET", path: a + "/drafts"},
		{method: "POST", path: a + "/drafts"},
		{method: "GET", path: a + "/drafts/d"},
		{method: "PUT", path: a + "/drafts/d"},
		{method: "DELETE", path: a + "/drafts/d"},
		{method: "GET", path: a + "/versions"},
		{method: "POST", path: a + "/versions"},
		{method: "GET", path: a + "/versions/1"},
		{method: "GET", path: a + "/dependents"},
		{method: "POST", path: a + "/render"},
		{method: "GET", path: a + "/resolve"},
		{method: "POST", path: a + "/resolve"},
		{method: "GET", path: a + "/aliases"},
		{method: "POST", path: a + "/aliases/" + string(promptv1.AliasProduction) + "/compatibility"},
		{method: "POST", path: testReleasePath(a, promptv1.AliasProduction, promptv1.ReleaseActionPromote)},
		{method: "POST", path: testReleasePath(a, promptv1.AliasProduction, promptv1.ReleaseActionRollback)},
		{method: "GET", path: a + "/audits"},
		{method: "POST", path: a + "/audits/id/resolve"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			expectAuthCode(t, requestHTTP(router, tc.method, tc.path, "", "", nil), 401, "AUTH_REQUIRED")
			expectAuthCode(
				t,
				requestHTTP(router, tc.method, tc.path, "denied-key", "", nil),
				403,
				promptv1.CodeAccessDenied,
			)
			expectAuthCode(
				t,
				requestHTTP(router, tc.method, tc.path, "missing-scope-key", "", nil),
				404,
				"SCOPE_NOT_FOUND",
			)
			expectAuthCode(
				t,
				requestHTTP(router, tc.method, tc.path, "unavailable-key", "", nil),
				503,
				promptv1.CodeIdentityUnavailable,
			)
			for _, scope := range []struct {
				tenant   []string
				projects []string
				code     string
			}{
				{projects: []string{"project"}, code: "SCOPE_REQUIRED"},
				{code: "SCOPE_REQUIRED"},
				{tenant: []string{"tenant"}, projects: []string{""}, code: "INVALID_SCOPE"},
				{tenant: []string{"tenant"}, projects: []string{"project", "project"}, code: "INVALID_SCOPE"},
				{tenant: []string{"tenant", "tenant"}, code: "INVALID_SCOPE"},
			} {
				req := httptest.NewRequest(tc.method, tc.path, nil)
				req.Header[http.CanonicalHeaderKey(constants.HeaderTenantID)] = scope.tenant
				req.Header[http.CanonicalHeaderKey(constants.HeaderProjectID)] = scope.projects
				req.Header.Set(constants.HeaderAuthorization, "Bearer writer-key")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				expectAuthCode(t, rec, 400, scope.code)
			}
		})
	}
	expectCode(
		t,
		requestHTTP(router, "POST", assetsPath, "writer-key", "", nil),
		400,
		promptv1.CodeInvalidParameter,
	)
	expectAuthCode(
		t,
		requestHTTP(router, "POST", a+"/archive", "writer-key", "", nil),
		403,
		promptv1.CodeAccessDenied,
	)
}

func TestM1HTTPWorkflow(t *testing.T) {
	database := testDatabase(t)
	peer, server := newArtifactPeer(t)
	artifact, err := client.NewArtifact(
		client.ArtifactConfig{Endpoint: server.URL, ServiceAPIKey: "artifact-peer-key"},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = artifact.Close() })
	controller, router := testRouter(t, database, artifact)
	write := func(method, path, key string, data any) *httptest.ResponseRecorder {
		return requestHTTP(router, method, path, "writer-key", key, data)
	}
	admin := func(method, path, key string, data any) *httptest.ResponseRecorder {
		return requestHTTP(router, method, path, "admin-key", key, data)
	}

	expectCode(
		t,
		write(
			"POST",
			assetsPath,
			"invalid",
			map[string]any{
				"kind":       promptv1.AssetKindSnippet,
				"name":       "bad",
				"promptType": promptspec.TypeText,
			},
		),
		400,
		promptv1.CodeInvalidParameter,
	)
	expectCode(
		t,
		write("POST", assetsPath, "invalid", promptv1.CreateAssetRequest{
			Kind: promptv1.AssetKindSnippet, Name: "bad", PromptType: json.RawMessage("null"),
		}),
		400,
		promptv1.CodeInvalidParameter,
	)
	assetInput := map[string]any{
		"kind":       promptv1.AssetKindPrompt,
		"promptType": promptspec.TypeText,
		"name":       "Support.V1",
	}
	a := expect[promptv1.AssetResponse](t, write("POST", assetsPath, "create", assetInput), 201)
	again := expect[promptv1.AssetResponse](t, write("POST", assetsPath, "create", assetInput), 201)
	if a.ID != again.ID || a.LatestVersion != 0 || a.Kind != promptv1.AssetKindPrompt {
		t.Fatalf("asset replay %+v / %+v", a, again)
	}
	expectCode(
		t,
		write(
			"POST",
			assetsPath,
			"create",
			map[string]any{
				"kind":       promptv1.AssetKindPrompt,
				"promptType": promptspec.TypeText,
				"name":       "different",
			},
		),
		409,
		promptv1.CodeIdempotentParameterMismatch,
	)
	expectCode(
		t,
		write(
			"POST",
			assetsPath,
			"create",
			map[string]any{
				"kind":        promptv1.AssetKindPrompt,
				"promptType":  promptspec.TypeText,
				"name":        "Support.V1",
				"description": "changed",
			},
		),
		409,
		promptv1.CodeIdempotentParameterMismatch,
	)
	expectCode(
		t,
		write(
			"POST",
			assetsPath,
			"another",
			map[string]any{
				"kind":       promptv1.AssetKindPrompt,
				"promptType": promptspec.TypeText,
				"name":       "support.v1",
			},
		),
		409,
		promptv1.CodeResourceAlreadyExists,
	)
	path := assetsPath + "/" + a.ID.String()
	expectCode(
		t,
		requestScopedHTTP(router, "GET", path, "writer-key", "", "other", nil),
		404,
		promptv1.CodeResourceNotFound,
	)
	expectCode(
		t,
		write("PATCH", path, "", map[string]any{"prodRequireAdmin": true}),
		403,
		promptv1.CodeForbiddenManageRequired,
	)
	expectCode(
		t,
		write("PATCH", path, "", map[string]any{"prodRequireEval": true}),
		400,
		promptv1.CodeFeatureNotEnabled,
	)
	patched := expect[promptv1.AssetResponse](
		t,
		admin(
			"PATCH",
			path,
			"",
			map[string]any{
				"name":             "Support.Current",
				"prodRequireAdmin": true,
				"labels":           map[string]string{"team": "support"},
			},
		),
		200,
	)
	listed := expect[promptv1.ListAssetsResponse](
		t,
		write(
			"GET",
			assetsPath+"?kind="+string(
				promptv1.AssetKindPrompt,
			)+"&promptType="+string(
				promptspec.TypeText,
			)+"&query=current&limit=1",
			"",
			nil,
		),
		200,
	)
	if patched.Name != "Support.Current" || patched.Labels["team"] != "support" || !patched.ProdRequireAdmin ||
		len(listed.Items) != 1 || listed.Items[0].ID != a.ID {
		t.Fatalf("asset update/filter failed: %+v %+v", patched, listed)
	}

	snippet := expect[promptv1.AssetResponse](
		t,
		write(
			"POST",
			assetsPath,
			"snippet",
			promptv1.CreateAssetRequest{Kind: promptv1.AssetKindSnippet, Name: "Rules"},
		),
		201,
	)
	const historicalSnippetID = "d3fd09bf-083c-8af4-bbd1-c28fdace19f4"
	if snippet.ID.String() != historicalSnippetID || snippet.PromptType != nil {
		t.Fatalf("unexpected snippet identity or prompt type: %+v", snippet)
	}
	snippetPath := assetsPath + "/" + snippet.ID.String()
	sv := expect[promptv1.PublishVersionResponse](
		t,
		write("POST", snippetPath+"/versions", "publish-snippet", map[string]any{
			"snippetSource": map[string]any{"category": "guardrail", "content": "Be concise."},
		}),
		201,
	)
	uri := sv.Version.VersionURI
	makeSource := func(template, ref string, secondVariable bool) map[string]any {
		props := map[string]any{"name": map[string]any{"type": "string"}}
		required := []string{"name"}
		if secondVariable {
			props["zone"] = map[string]any{"type": "string"}
			required = append(required, "zone")
		}
		source := map[string]any{
			"body": map[string]any{"template": template},
			"variablesSchema": map[string]any{
				"type":                 "object",
				"properties":           props,
				"required":             required,
				"additionalProperties": false,
			},
		}
		if ref != "" {
			source["snippets"] = map[string]any{"rules": map[string]any{"artifactURI": ref}}
		}
		return source
	}
	v1source := makeSource("{{> rules}} Hi {{name}}", uri, false)
	inline := func(input any) map[string]any { return map[string]any{"promptSource": input} }
	for i, text := range []string{"", " \t\n"} {
		payload := inline(makeSource(text, "", false))
		blankDraft := expect[promptv1.DraftResponse](
			t,
			write("POST", path+"/drafts", fmt.Sprintf("empty-draft-%d", i), payload),
			201,
		)
		draftErr := expectCode(
			t,
			write("POST", path+"/versions", fmt.Sprintf("empty-ver-%d", i), map[string]any{
				"draftID": blankDraft.DraftID, "expectedDraftRevision": blankDraft.Revision,
			}),
			400,
			promptv1.CodeInvalidParameter,
		)
		if draftErr.Details["field"] != "body.template" {
			t.Fatalf("empty draft text error %+v", draftErr)
		}
		err := expectCode(
			t,
			write("POST", path+"/versions", fmt.Sprintf("empty-inline-%d", i), payload),
			400,
			promptv1.CodeInvalidParameter,
		)
		if err.Details["field"] != "body.template" {
			t.Fatalf("empty text error %+v", err)
		}
		expect[any](
			t,
			write(
				"DELETE",
				fmt.Sprintf(
					"%s/drafts/%s?expectedRevision=%d",
					path,
					blankDraft.DraftID,
					blankDraft.Revision,
				),
				"",
				nil,
			),
			204,
		)
	}
	expectCode(t, write("POST", path+"/versions", "cross", inline(makeSource("{{> rules}} Hi {{name}}",
		strings.Replace(uri, "/project/", "/other/", 1), false))), 400, promptv1.CodeSnippetReferenceInvalid)
	expectCode(
		t,
		write(
			"POST",
			path+"/versions",
			"secret",
			inline(makeSource("Hi {{name}} "+"AKIA"+"ABCDEFGHIJKLMNOP", "", false)),
		),
		400,
		promptv1.CodeSecretDetected,
	)
	expectCode(
		t,
		write(
			"POST",
			path+"/versions",
			"size",
			inline(makeSource("{{name}}"+strings.Repeat("a", 128<<10), "", false)),
		),
		413,
		promptv1.CodePayloadTooLarge,
	)
	d := expect[promptv1.DraftResponse](t, write("POST", path+"/drafts", "draft", inline(v1source)), 201)
	draftPath := path + "/drafts/" + d.DraftID
	full := expect[promptv1.DraftResponse](t, write("GET", draftPath, "", nil), 200)
	requestedLimit := make(chan string, 1)
	peer.mu.Lock()
	peer.beforeRequest = func(r *http.Request) {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/drafts") {
			requestedLimit <- r.URL.Query().Get("limit")
		}
	}
	peer.mu.Unlock()
	summaries := expect[promptv1.ListDraftsResponse](t, write("GET", path+"/drafts?limit=100", "", nil), 200)
	peer.mu.Lock()
	peer.beforeRequest = nil
	peer.mu.Unlock()
	select {
	case limit := <-requestedLimit:
		if limit != "20" {
			t.Fatalf("upstream draft limit = %q, want 20", limit)
		}
	default:
		t.Fatal("no upstream draft list request")
	}
	if full.CreatedBy != "writer" || len(summaries.Items) != 1 || summaries.Items[0].CreatedBy != "writer" {
		t.Fatal("draft creator missing")
	}
	expectCode(
		t,
		write("PUT", draftPath, "stale", map[string]any{"promptSource": v1source, "expectedRevision": 2}),
		409,
		promptv1.CodeRevisionConflict,
	)
	d = expect[promptv1.DraftResponse](
		t,
		write("PUT", draftPath, "edit", map[string]any{"promptSource": v1source, "expectedRevision": 1}),
		200,
	)
	preview := expect[promptv1.RenderResponse](
		t,
		write(
			"POST",
			path+"/render",
			"",
			map[string]any{"draftID": d.DraftID, "variables": map[string]any{"name": "Ada"}},
		),
		200,
	)
	if preview.SystemPrompt == nil || *preview.SystemPrompt != "Be concise. Hi Ada" ||
		len(preview.Manifest.SnippetURIs) != 1 || preview.Manifest.VariablesDigest == "" {
		t.Fatalf("preview %+v", preview)
	}

	peer.mu.Lock()
	peer.editOnPublish = d.DraftID
	peer.mu.Unlock()
	publish := map[string]any{"draftID": d.DraftID, "expectedDraftRevision": d.Revision, "commitMessage": "initial"}
	v1 := expect[promptv1.PublishVersionResponse](t, write("POST", path+"/versions", "publish", publish), 201)
	if !v1.DraftRetained || v1.DraftRetainedReason != promptv1.DraftRetainedRevisionConflict ||
		v1.Version.PromptPayload.CompiledTemplate != "Be concise. Hi {{name}}" {
		t.Fatalf("two-step publication %+v", v1)
	}
	expectCode(t, write("DELETE", draftPath+"?expectedRevision=2", "", nil), 409, promptv1.CodeRevisionConflict)
	expect[any](t, write("DELETE", draftPath+"?expectedRevision=3", "", nil), 204)
	replay := expect[promptv1.PublishVersionResponse](t, write("POST", path+"/versions", "publish", publish), 201)
	if replay.Version.VersionID != v1.Version.VersionID || replay.DraftRetained {
		t.Fatalf("publication replay %+v", replay)
	}
	changed := map[string]any{
		"draftID":               d.DraftID,
		"expectedDraftRevision": d.Revision,
		"commitMessage":         "different",
	}
	expectCode(
		t,
		write("POST", path+"/versions", "publish", changed),
		409,
		promptv1.CodeIdempotentParameterMismatch,
	)
	clone := expect[promptv1.DraftResponse](
		t,
		write("POST", path+"/drafts", "clone", map[string]any{"sourceVersionNumber": 1}),
		201,
	)
	if clone.PromptSource.Body.Template != v1.Version.PromptPayload.Body.Template ||
		clone.PromptSource.Snippets["rules"].ContentDigest != "" {
		t.Fatalf("cloned draft %+v", clone)
	}
	clonePath := path + "/drafts/" + clone.DraftID
	expectCode(t, write("DELETE", clonePath, "", nil), 400, promptv1.CodeInvalidParameter)
	var form bytes.Buffer
	multipartForm := multipart.NewWriter(&form)
	if err := multipartForm.WriteField("expectedRevision", "1"); err != nil {
		t.Fatal(err)
	}
	if err := multipartForm.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ contentType, body string }{
		{contentType: "application/x-www-form-urlencoded", body: "expectedRevision=1"},
		{contentType: multipartForm.FormDataContentType(), body: form.String()},
	} {
		req := httptest.NewRequest("DELETE", clonePath, strings.NewReader(tc.body))
		req.Header.Set(constants.HeaderTenantID, "tenant")
		req.Header.Set(constants.HeaderProjectID, "project")
		req.Header.Set(constants.HeaderAuthorization, "Bearer writer-key")
		req.Header.Set(constants.HeaderContentType, tc.contentType)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		expectCode(t, res, 400, promptv1.CodeInvalidParameter)
	}
	expect[any](t, write("DELETE", clonePath+"?expectedRevision=1", "", nil), 204)

	v2 := expect[promptv1.PublishVersionResponse](
		t,
		write("POST", path+"/versions", "v2", inline(makeSource("Hi {{name}} from {{zone}}", "", true))),
		201,
	)
	if v2.Version.Number != 2 {
		t.Fatalf("got version %d", v2.Version.Number)
	}
	// Version 2 has advanced the high-water mark. A missing projection for
	// version 1 must still be restored, and the next read must avoid writing.
	if err := database.Where("prompt_asset_id = ? AND prompt_version = ?", a.ID, 1).
		Delete(&table.PromptDependency{}).
		Error; err != nil {
		t.Fatal(err)
	}
	var dependencyWrites atomic.Int64
	if err := database.Callback().
		Create().
		Before("gorm:create").
		Register("test:count_dependency_writes", func(tx *gorm.DB) {
			if tx.Statement.Table == "prompt_dependencies" {
				dependencyWrites.Add(1)
			}
		}); err != nil {
		t.Fatal(err)
	}
	versions := expect[promptv1.ListVersionsResponse](t, write("GET", path+"/versions", "", nil), 200)
	expect[promptv1.ListVersionsResponse](t, write("GET", path+"/versions", "", nil), 200)
	if got := dependencyWrites.Load(); got != 1 {
		t.Fatalf("dependency writes across two list calls = %d, want 1 repair", got)
	}
	version := expect[promptv1.ProjectVersion](t, write("GET", path+"/versions/1", "", nil), 200)
	if len(versions.Items) != 2 || version.VersionURI != v1.Version.VersionURI {
		t.Fatal("versions were not returned")
	}
	detail := expect[promptv1.AssetResponse](t, write("GET", path, "", nil), 200)
	if detail.LatestVersion != 2 {
		t.Fatalf("latest version %+v", detail)
	}
	expectCode(t, write("GET", path+"/resolve?alias=latest", "", nil), 400, promptv1.CodeInvalidParameter)
	expectCode(
		t,
		write("POST", path+"/aliases/latest/compatibility", "", map[string]int{"targetVersion": 1}),
		400,
		promptv1.CodeInvalidParameter,
	)
	peer.mu.Lock()
	reads := peer.aliasReads
	peer.mu.Unlock()
	history := expect[struct{ ActiveItems, HistoricalItems []promptv1.Dependent }](
		t,
		write("GET", snippetPath+"/dependents", "", nil),
		200,
	)
	if len(history.ActiveItems) != 0 || len(history.HistoricalItems) != 1 {
		t.Fatalf("dependents %+v", history)
	}

	aliasPath := path + "/aliases"
	now := time.Now().UTC()
	deletedKey := a.ArtifactID + "/" + string(promptv1.AliasPreview)
	peer.mu.Lock()
	if got := peer.aliasReads - reads; got != 3 {
		t.Errorf("upstream alias reads with no audit = %d, want 3", got)
	}
	peer.aliases[deletedKey] = artifactv1.AliasResponse{
		ArtifactID: a.ArtifactID, Name: string(promptv1.AliasPreview), Revision: 7, DeletedAt: &now,
	}
	peer.mu.Unlock()
	missing := expect[promptv1.ListAliasesResponse](t, write("GET", aliasPath, "", nil), 200)
	peer.mu.Lock()
	delete(peer.aliases, deletedKey)
	peer.mu.Unlock()
	if len(missing.Items) != 3 || missing.Items[2].VersionNumber != nil ||
		missing.Items[1].Revision != 7 || missing.Items[1].UpdatedAt != nil {
		t.Fatalf("aliases %+v", missing)
	}
	prod := aliasPath + "/" + string(promptv1.AliasProduction)
	promoteProd := testReleasePath(path, promptv1.AliasProduction, promptv1.ReleaseActionPromote)
	rollbackProd := testReleasePath(path, promptv1.AliasProduction, promptv1.ReleaseActionRollback)
	targetOne := map[string]any{"targetVersion": 1}
	targetTwo := map[string]any{"targetVersion": 2}
	expectCode(
		t,
		write("POST", promoteProd, "prod", targetOne),
		403,
		promptv1.CodeForbiddenManageRequired,
	)
	release := expect[promptv1.ReleaseAudit](
		t,
		admin("POST", promoteProd, "prod", targetOne),
		200,
	)
	if release.Status != promptv1.ReleaseStatusSucceeded || release.ToAliasRevision == nil ||
		*release.ToAliasRevision != 1 {
		t.Fatalf("release %+v", release)
	}
	if got := expect[promptv1.ReleaseAudit](
		t,
		admin("POST", promoteProd, "prod", targetOne),
		200,
	); got.ID != release.ID {
		t.Fatal("release replay changed audit")
	}
	expectCode(
		t,
		admin("POST", promoteProd, "prod", targetTwo),
		409,
		promptv1.CodeIdempotentParameterMismatch,
	)
	aliases := expect[promptv1.ListAliasesResponse](t, write("GET", aliasPath, "", nil), 200)
	updated := aliases.Items[2].UpdatedAt
	if release.ResolvedAt == nil || updated == nil || !updated.Equal(*release.ResolvedAt) {
		t.Fatalf("production updatedAt = %v, want %v", updated, release.ResolvedAt)
	}
	peer.mu.Lock()
	reads = peer.aliasReads
	peer.mu.Unlock()
	active := expect[struct{ ActiveItems, HistoricalItems []promptv1.Dependent }](
		t,
		write("GET", snippetPath+"/dependents", "", nil),
		200,
	)
	if len(active.ActiveItems) != 1 || active.ActiveItems[0].Aliases[0] != promptv1.AliasProduction {
		t.Fatalf("active dependents %+v", active)
	}
	peer.mu.Lock()
	if got := peer.aliasReads - reads; got != 0 {
		t.Errorf("upstream alias reads with local audit = %d, want 0", got)
	}
	peer.mu.Unlock()
	parsed := expect[promptv1.ProjectVersion](
		t,
		write("POST", path+"/resolve", "", map[string]string{"alias": string(promptv1.AliasProduction)}),
		200,
	)
	if parsed.Number != 1 {
		t.Fatalf("resolved %+v", parsed)
	}
	httpServer := httptest.NewServer(router)
	defer httpServer.Close()
	sdk, err := promptv1.NewClient(promptv1.ClientConfig{Endpoint: httpServer.URL, Token: "writer-key"})
	if err != nil {
		t.Fatal(err)
	}
	defer sdk.Close()
	sdkResult, err := sdk.Resolve(
		t.Context(),
		promptv1.ResolveRequest{
			TenantID:  "tenant",
			ProjectID: "project",
			AssetID:   a.ID.String(),
			Alias:     promptv1.AliasProduction,
		},
	)
	if err != nil || sdkResult.VersionURI != parsed.VersionURI {
		t.Fatalf("SDK resolved %+v: %v", sdkResult, err)
	}

	comparison := expect[promptv1.CompatibilityResponse](
		t,
		write("POST", prod+"/compatibility", "", targetTwo),
		200,
	)
	if comparison.Compatible || len(comparison.BreakingChanges) == 0 || comparison.BreakingChanges[0].Field == "" ||
		comparison.Warnings == nil {
		t.Fatalf("compatibility %+v", comparison)
	}
	expect[promptv1.AssetResponse](t, admin("PATCH", path, "", map[string]any{"prodRequireAdmin": false}), 200)
	blocked := expectCode(
		t,
		write("POST", promoteProd, "incompatible", targetTwo),
		409,
		promptv1.CodeSchemaIncompatible,
	)
	if blocked.Details["breakingChanges"] == nil || blocked.Details["warnings"] == nil {
		t.Fatalf("compatibility details %+v", blocked.Details)
	}
	expectCode(
		t,
		admin(
			"POST",
			promoteProd,
			"invalid-force",
			map[string]any{"targetVersion": 2, "force": true, "reason": " "},
		),
		400,
		promptv1.CodeInvalidParameter,
	)
	expectCode(
		t,
		write(
			"POST",
			testReleasePath(path, promptv1.AliasPreview, promptv1.ReleaseActionPromote),
			"force",
			map[string]any{"targetVersion": 2, "force": true, "reason": "migration"},
		),
		403,
		promptv1.CodeForbiddenManageRequired,
	)
	expect[promptv1.ReleaseAudit](
		t,
		admin(
			"POST",
			promoteProd,
			"force",
			map[string]any{"targetVersion": 2, "force": true, "reason": "migration"},
		),
		200,
	)
	expectCode(
		t,
		admin("POST", rollbackProd, "missing-reason", targetOne),
		400,
		promptv1.CodeInvalidParameter,
	)
	expectCode(
		t,
		admin(
			"POST",
			rollbackProd,
			"incompatible-rollback",
			map[string]any{"targetVersion": 1, "reason": "rollback"},
		),
		409,
		promptv1.CodeSchemaIncompatible,
	)
	expect[promptv1.ReleaseAudit](
		t,
		admin(
			"POST",
			rollbackProd,
			"rollback",
			map[string]any{"targetVersion": 1, "force": true, "reason": "rollback"},
		),
		200,
	)

	t.Run("Lease and manual resolution", func(t *testing.T) {
		exerciseLeases(t, database, peer, controller, router, path, a)
	})

	for _, alias := range []promptv1.ReleaseAlias{promptv1.AliasStaging, promptv1.AliasPreview} {
		env := aliasPath + "/" + string(alias)
		check := expect[promptv1.CompatibilityResponse](
			t,
			write("POST", env+"/compatibility", "", targetTwo),
			200,
		)
		if check.Compatible || len(check.BreakingChanges) == 0 {
			t.Fatalf("%s promptv1.CompatibilityResponse preview %+v", alias, check)
		}
		expect[promptv1.ReleaseAudit](
			t,
			write("POST", env+"/"+string(promptv1.ReleaseActionPromote), "unforced", targetTwo),
			200,
		)
	}
	history = expect[struct{ ActiveItems, HistoricalItems []promptv1.Dependent }](
		t,
		write("GET", snippetPath+"/dependents", "", nil),
		200,
	)
	if len(history.ActiveItems) != 1 ||
		!slices.Equal(history.ActiveItems[0].Aliases, []promptv1.ReleaseAlias{promptv1.AliasProduction}) {
		t.Fatalf("dependents used an older succeeded audit: %+v", history)
	}
	for _, alias := range []promptv1.ReleaseAlias{promptv1.AliasStaging, promptv1.AliasPreview} {
		expect[promptv1.ReleaseAudit](
			t,
			write(
				"POST",
				testReleasePath(path, alias, promptv1.ReleaseActionRollback),
				"unforced",
				map[string]any{
					"targetVersion": 1, "reason": "rollback",
				},
			),
			200,
		)
	}

	expectAuthCode(t, write("POST", path+"/archive", "arch", nil), 403, promptv1.CodeAccessDenied)
	archived := expect[promptv1.AssetResponse](t, admin("POST", path+"/archive", "arch", nil), 200)
	if archived.ArchivedAt == nil {
		t.Fatal("archival timestamp absent")
	}
	expectCode(t, write("POST", path+"/drafts", "after", inline(v1source)), 409, promptv1.CodeArtifactArchived)
	expectCode(t, write("POST", path+"/versions", "after", inline(v1source)), 409, promptv1.CodeArtifactArchived)
	expectCode(
		t,
		admin("POST", promoteProd, "after", targetOne),
		409,
		promptv1.CodeArtifactArchived,
	)
	expect[promptv1.ProjectVersion](t, write("GET", path+"/versions/1", "", nil), 200)
	excluded := expect[promptv1.ListAssetsResponse](
		t,
		write("GET", assetsPath+"?kind="+string(promptv1.AssetKindPrompt), "", nil),
		200,
	)
	included := expect[promptv1.ListAssetsResponse](
		t,
		write("GET", assetsPath+"?kind="+string(promptv1.AssetKindPrompt)+"&includeArchived=true", "", nil),
		200,
	)
	if len(excluded.Items) != 0 || len(included.Items) != 1 {
		t.Fatal("archive filtering failed")
	}
}

func TestArtifactHTTPErrorMapping(t *testing.T) {
	database := testDatabase(t)
	peer, upstream := newArtifactPeer(t)
	var rejectLookups, rejectRecheck atomic.Bool
	var deletedDraft atomic.Pointer[artifactv1.DraftDeletedResponse]
	var rejectedAliasLookups, assetChecks atomic.Int32
	artifactServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case rejectLookups.Load() && (strings.HasSuffix(r.URL.Path, "/versions") || r.URL.Path == "/v1/resolve"):
			if r.URL.Path == "/v1/resolve" {
				rejectedAliasLookups.Add(1)
			}
			upstreamError(w, 401, "AUTH_REQUIRED")
			return
		case rejectRecheck.Load() && r.Method == "GET" && strings.Count(r.URL.Path, "/") == 3:
			if assetChecks.Add(1) == 2 {
				upstreamError(w, 401, "AUTH_REQUIRED")
				return
			}
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/drafts"):
			if deleted := deletedDraft.Load(); deleted != nil {
				success(w, 410, deleted)
				return
			}
		}
		upstream.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(artifactServer.Close)
	artifact, err := client.NewArtifact(client.ArtifactConfig{
		Endpoint: artifactServer.URL, ServiceAPIKey: "artifact-peer-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = artifact.Close() })
	_, router := testRouter(t, database, artifact)
	call := func(method, path, key string, value any) *httptest.ResponseRecorder {
		return requestHTTP(router, method, path, "writer-key", key, value)
	}
	asset := expect[promptv1.AssetResponse](t, call(
		"POST",
		assetsPath,
		"create",
		map[string]string{
			"kind":       string(promptv1.AssetKindPrompt),
			"promptType": string(promptspec.TypeText),
			"name":       "Upstream.Errors",
		},
	), 201)
	path := assetsPath + "/" + asset.ID.String()
	source := map[string]any{"promptSource": map[string]any{
		"body":            map[string]string{"template": "Publishable text"},
		"variablesSchema": map[string]any{"type": "object", "properties": map[string]any{}},
	}}
	published := expect[promptv1.PublishVersionResponse](t, call("POST", path+"/versions", "publish", source), 201)
	target := map[string]int{"targetVersion": 1}
	expect[promptv1.ReleaseAudit](
		t,
		call(
			"POST",
			testReleasePath(path, promptv1.AliasStaging, promptv1.ReleaseActionPromote),
			"prime",
			target,
		),
		200,
	)

	t.Run("service credential rejection preserves fallback and stale alias", func(t *testing.T) {
		server := httptest.NewServer(router)
		t.Cleanup(server.Close)
		sdk, err := promptv1.NewClient(promptv1.ClientConfig{
			Endpoint: server.URL, APIKey: "writer-key", CacheTTL: time.Nanosecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sdk.Close() })
		alias := promptv1.ResolveRequest{
			TenantID:  "tenant",
			ProjectID: "project",
			AssetID:   asset.ID.String(),
			Alias:     promptv1.AliasStaging,
		}
		primed, err := sdk.Resolve(t.Context(), alias)
		if err != nil || primed.CacheHit || primed.VersionID != published.Version.VersionID {
			t.Fatalf("prime alias cache: %+v, %v", primed, err)
		}

		rejectLookups.Store(true)
		t.Cleanup(func() { rejectLookups.Store(false) })
		expectCode(t, call("GET", path+"/versions/1", "", nil), 503, promptv1.CodeArtifactStoreUnavailable)
		expectCode(
			t,
			call("GET", path+"/resolve?version=1", "", nil),
			503,
			promptv1.CodeArtifactStoreUnavailable,
		)
		fixed := alias
		fixed.Alias, fixed.VersionNumber = "", 1
		cold, err := promptv1.NewClient(promptv1.ClientConfig{Endpoint: server.URL, APIKey: "writer-key"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cold.Close() })
		fallback := promptv1.WithFallback(*published.Version.PromptPayload)
		resolved, err := cold.Resolve(t.Context(), fixed, fallback)
		if err != nil || !resolved.FallbackUsed || resolved.CacheHit {
			t.Fatalf("cold lookup did not use fallback: %+v, %v", resolved, err)
		}

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		retry := time.NewTicker(time.Millisecond)
		defer retry.Stop()
		// Starting the second failed refresh proves the first failure completed.
		for rejectedAliasLookups.Load() < 2 {
			stale, err := sdk.Resolve(ctx, alias, fallback)
			if err != nil || !stale.CacheHit || stale.FallbackUsed || stale.VersionID != primed.VersionID {
				t.Fatalf("failed refresh did not preserve stale alias: %+v, %v", stale, err)
			}
			select {
			case <-retry.C:
			case <-ctx.Done():
				t.Fatalf(
					"received %d rejected alias refreshes, want at least two",
					rejectedAliasLookups.Load(),
				)
			}
		}
	})

	t.Run("release recheck failure replays the stored response", func(t *testing.T) {
		rejectRecheck.Store(true)
		t.Cleanup(func() { rejectRecheck.Store(false) })
		preview := path + "/aliases/" + string(
			promptv1.AliasPreview,
		) + "/" + string(
			promptv1.ReleaseActionPromote,
		)
		const key = "recheck"
		first := expectCode(t, call("POST", preview, key, target), 503, promptv1.CodeArtifactStoreUnavailable)
		replayed := expectCode(
			t,
			call("POST", preview, key, target),
			503,
			promptv1.CodeArtifactStoreUnavailable,
		)
		row, err := table.GetPromptReleaseAuditByRequestKey(
			t.Context(),
			database,
			"tenant",
			"project",
			deriveRequestKey(
				"writer",
				"/v1/tenants/tenant/projects/project"+strings.TrimPrefix(preview, "/v1"),
				key,
			),
		)
		if err != nil {
			t.Fatal(err)
		}
		stored := replayMeta(row).Failure
		if row.Status != promptv1.ReleaseStatusFailed || stored == nil || stored.Status != 503 ||
			stored.Code != first.Code ||
			stored.Message != first.Message ||
			replayed.Message != first.Message ||
			assetChecks.Load() != 2 {
			t.Fatalf("unexpected audit or replay: status=%s stored=%+v first=%+v replay=%+v checks=%d",
				row.Status, stored, first, replayed, assetChecks.Load())
		}
		peer.mu.Lock()
		defer peer.mu.Unlock()
		if peer.aliasWrites != 1 {
			t.Fatalf("failed recheck attempted an alias write: total writes=%d", peer.aliasWrites)
		}
	})

	t.Run("deleted draft receipt maps to not found", func(t *testing.T) {
		draft := expect[promptv1.DraftResponse](t, call("POST", path+"/drafts", "draft", source), 201)
		expect[any](t, call("DELETE", path+"/drafts/"+draft.DraftID+"?expectedRevision=1", "", nil), 204)
		deletedDraft.Store(&artifactv1.DraftDeletedResponse{
			ErrorResponse: *failure(410, artifactv1.CodeDraftDeleted, "Draft was deleted"),
			Draft:         artifactv1.DraftIdentity{ID: draft.DraftID, ArtifactID: asset.ArtifactID},
		})
		expectCode(t, call("POST", path+"/drafts", "draft", source), 404, promptv1.CodeResourceNotFound)
	})
}

func TestM1RemoteCallsOutsideTransactions(t *testing.T) {
	database := testDatabase(t)
	peer, server := newArtifactPeer(t)
	artifact, err := client.NewArtifact(
		client.ArtifactConfig{Endpoint: server.URL, ServiceAPIKey: "artifact-peer-key"},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = artifact.Close() })
	_, router := testRouter(t, database, artifact)

	start := func(method, path, actor, key string, value any) <-chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- requestHTTP(router, method, path, actor, key, value) }()
		return done
	}
	wait := func(t *testing.T, done <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		t.Helper()
		select {
		case res := <-done:
			return res
		case <-time.After(3 * time.Second):
			t.Fatal("HTTP request did not return")
			return nil
		}
	}
	block := func(t *testing.T, method, path string) (<-chan struct{}, func()) {
		t.Helper()
		entered, resume := make(chan struct{}), make(chan struct{})
		var first atomic.Bool
		peer.mu.Lock()
		peer.beforeRequest = func(r *http.Request) {
			if r.Method == method && r.URL.Path == path && first.CompareAndSwap(false, true) {
				close(entered)
				select {
				case <-resume:
				case <-r.Context().Done():
				}
			}
		}
		peer.mu.Unlock()
		unblock := sync.OnceFunc(func() {
			peer.mu.Lock()
			peer.beforeRequest = nil
			peer.mu.Unlock()
			close(resume)
		})
		t.Cleanup(unblock)
		return entered, unblock
	}
	waitEntered := func(t *testing.T, entered <-chan struct{}) {
		t.Helper()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("HTTP request did not reach Artifact Store")
		}
	}

	input := map[string]string{
		"kind":       string(promptv1.AssetKindPrompt),
		"promptType": string(promptspec.TypeText),
		"name":       "Concurrent",
	}
	var winner promptv1.AssetResponse
	t.Run("create name race", func(t *testing.T) {
		entered, unblock := block(t, "POST", "/v1/artifacts")
		loser := start("POST", assetsPath, "writer-key", "loser", input)
		waitEntered(t, entered)
		winner = expect[promptv1.AssetResponse](
			t,
			wait(t, start("POST", assetsPath, "writer-key", "winner", input)),
			201,
		)
		unblock()
		expectCode(t, wait(t, loser), 409, promptv1.CodeResourceAlreadyExists)
		peer.mu.Lock()
		defer peer.mu.Unlock()
		if len(peer.assets) != 2 {
			t.Fatalf("got %d upstream assets, want one registered and one archived", len(peer.assets))
		}
		for id, asset := range peer.assets {
			if (id == winner.ArtifactID && asset.State != artifactv1.ArtifactActive) ||
				(id != winner.ArtifactID && asset.State != artifactv1.ArtifactArchived) {
				t.Fatalf("unexpected upstream asset state %s: %s", id, asset.State)
			}
		}
	})
	if winner.ID == uuid.Nil {
		t.FailNow()
	}
	path, remote := assetsPath+"/"+winner.ID.String(), "/v1/artifacts/"+winner.ArtifactID
	source := map[string]any{"promptSource": map[string]any{
		"body":            map[string]string{"template": "Publishable text"},
		"variablesSchema": map[string]any{"type": "object", "properties": map[string]any{}},
	}}
	expect[promptv1.PublishVersionResponse](
		t,
		requestHTTP(router, "POST", path+"/versions", "writer-key", "publish", source),
		201,
	)
	target := map[string]int{"targetVersion": 1}

	t.Run("release rechecks elevated permission", func(t *testing.T) {
		entered, unblock := block(t, "GET", remote)
		releasing := start(
			"POST",
			testReleasePath(path, promptv1.AliasProduction, promptv1.ReleaseActionPromote),
			"writer-key",
			"release",
			target,
		)
		waitEntered(t, entered)
		// This update takes the same row lock as release admission.
		expect[promptv1.AssetResponse](
			t,
			wait(t, start("PATCH", path, "admin-key", "", map[string]bool{"prodRequireAdmin": true})),
			200,
		)
		unblock()
		expectCode(t, wait(t, releasing), 403, promptv1.CodeForbiddenManageRequired)
		audits := expect[promptv1.ListAuditsResponse](
			t,
			requestHTTP(router, "GET", path+"/audits", "writer-key", "", nil),
			200,
		)
		if len(audits.Items) != 0 {
			t.Fatalf("denied release left audit rows: %+v", audits.Items)
		}
	})

	t.Run("archive releases the database row lock", func(t *testing.T) {
		entered, unblock := block(t, "POST", remote+"/archive")
		archiving := start("POST", path+"/archive", "admin-key", "archive", nil)
		waitEntered(t, entered)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		var locked struct{ ID uuid.UUID }
		if err := database.WithContext(ctx).
			Raw("SELECT id FROM prompt_assets WHERE id = ? FOR UPDATE NOWAIT", winner.ID).
			Scan(&locked).
			Error; err != nil ||
			locked.ID != winner.ID {
			t.Fatalf("could not lock asset during upstream archive: asset %s, %v", locked.ID, err)
		}
		staging := path + "/aliases/" + string(
			promptv1.AliasStaging,
		) + "/" + string(
			promptv1.ReleaseActionPromote,
		)
		expectCode(
			t,
			wait(t, start("POST", staging, "writer-key", "during-archive", target)),
			409,
			promptv1.CodeReleaseOperationPending,
		)
		unblock()
		if asset := expect[promptv1.AssetResponse](t, wait(t, archiving), 200); asset.ArchivedAt == nil {
			t.Fatal("archive did not update the local asset")
		}
		expectCode(
			t,
			wait(t, start("POST", staging, "writer-key", "after-archive", target)),
			409,
			promptv1.CodeArtifactArchived,
		)
	})

	t.Run("release re-checks remote archive after pending lock and backfills local state", func(t *testing.T) {
		if err := database.Model(&table.PromptAsset{}).
			Where("id = ?", winner.ID).
			Update("archived_at", nil).
			Error; err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		peer.mu.Lock()
		setState := func(state artifactv1.ArtifactState) {
			a := peer.assets[winner.ArtifactID]
			a.State = state
			peer.assets[winner.ArtifactID] = a
		}
		peer.beforeRequest = func(r *http.Request) {
			if r.Method == "GET" && r.URL.Path == remote && calls.Add(1) == 1 {
				// Simulate the race where pre-admission saw active just before a
				// remote archive committed with a failed local archived_at write.
				peer.mu.Lock()
				setState(artifactv1.ArtifactActive)
				peer.mu.Unlock()
			} else if r.Method == "GET" && r.URL.Path == remote {
				peer.mu.Lock()
				setState(artifactv1.ArtifactArchived)
				peer.mu.Unlock()
			}
		}
		peer.mu.Unlock()
		t.Cleanup(func() {
			peer.mu.Lock()
			peer.beforeRequest = nil
			setState(artifactv1.ArtifactArchived)
			peer.mu.Unlock()
		})
		staging := path + "/aliases/" + string(
			promptv1.AliasStaging,
		) + "/" + string(
			promptv1.ReleaseActionPromote,
		)
		expectCode(
			t,
			wait(t, start("POST", staging, "writer-key", "after-remote-archive-local-fail", target)),
			409,
			promptv1.CodeArtifactArchived,
		)
		var refreshed table.PromptAsset
		if err := database.Take(
			&refreshed,
			"id = ?",
			winner.ID,
		).Error; err != nil ||
			refreshed.ArchivedAt == nil {
			t.Fatalf("expected archived_at backfill, got %+v, %v", refreshed.ArchivedAt, err)
		}
		if calls.Load() < 2 {
			t.Fatalf("expected GetArtifact re-check after pending insert, got %d calls", calls.Load())
		}
	})
}

func exerciseLeases(
	t *testing.T,
	database *gorm.DB,
	peer *artifactPeer,
	controller *Service,
	router http.Handler,
	path string,
	a promptv1.AssetResponse,
) {
	t.Helper()
	transition := func(alias promptv1.ReleaseAlias, key, token string) *httptest.ResponseRecorder {
		return requestHTTP(
			router,
			"POST",
			testReleasePath(path, alias, promptv1.ReleaseActionPromote),
			token,
			key,
			map[string]int{"targetVersion": 1},
		)
	}
	audits := func(alias promptv1.ReleaseAlias) []promptv1.ReleaseAudit {
		return expect[promptv1.ListAuditsResponse](
			t,
			requestHTTP(router, "GET", path+"/audits?alias="+string(alias), "writer-key", "", nil),
			200,
		).Items
	}
	expire := func(alias promptv1.ReleaseAlias) {
		t.Helper()
		if err := database.Model(&table.PromptReleaseAudit{}).
			Where("asset_id = ? AND alias = ? AND status = ?", a.ID, alias, promptv1.ReleaseStatusPending).
			Update("lease_until", gorm.Expr("NOW() - INTERVAL '1 second'")).
			Error; err != nil {
			t.Fatal(err)
		}
	}
	reconcile := func() {
		t.Helper()
		if err := controller.ReconcileExpired(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	entered, resume := make(chan struct{}), make(chan struct{})
	peer.mu.Lock()
	peer.putMode, peer.putEntered, peer.putResume = "applied", entered, resume
	peer.mu.Unlock()
	resumed := false
	defer func() {
		if !resumed {
			close(resume)
		}
	}()
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- transition(promptv1.AliasStaging, "staging-one", "writer-key") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("alias write did not reach Artifact")
	}
	expectCode(
		t,
		transition(promptv1.AliasStaging, "staging-two", "writer-key"),
		409,
		promptv1.CodeReleaseOperationPending,
	)
	expectCode(
		t,
		requestHTTP(router, "POST", path+"/archive", "admin-key", "cannot-archive-yet", nil),
		409,
		promptv1.CodeReleaseOperationPending,
	)
	reconcile()
	if stage := audits(promptv1.AliasStaging); len(stage) != 1 || stage[0].Status != promptv1.ReleaseStatusPending {
		t.Fatalf("unexpired release was scanned: %+v", stage)
	}
	close(resume)
	resumed = true
	select {
	case pending := <-result:
		expectCode(t, pending, 503, promptv1.CodeReleaseOutcomeUnknown)
	case <-time.After(5 * time.Second):
		t.Fatal("alias write did not return")
	}
	peer.mu.Lock()
	peer.putEntered, peer.putResume = nil, nil
	peer.mu.Unlock()
	func() {
		tasks, err := controller.NewReconcileManager(time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err := tasks.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := tasks.Stop(ctx); err != nil {
				t.Error(err)
			}
		}()
		// The manager schedules this scan on a tick, without an explicit Exec.
		expire(promptv1.AliasStaging)
		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			if audits(promptv1.AliasStaging)[0].Status == promptv1.ReleaseStatusSucceeded {
				return
			}
			select {
			case <-deadline.C:
				t.Fatal("background reconciler did not close the expired lease")
			case <-tick.C:
			}
		}
	}()
	if fixed := expect[promptv1.ReleaseAudit](
		t,
		transition(promptv1.AliasStaging, "staging-one", "writer-key"),
		200,
	); fixed.ToAliasRevision == nil ||
		*fixed.ToAliasRevision != 1 {
		t.Fatalf("reconciliation did not record the applied revision: %+v", fixed)
	}

	peer.mu.Lock()
	peer.putMode = "not-applied"
	peer.mu.Unlock()
	expectCode(
		t,
		transition(promptv1.AliasPreview, "no-effect", "writer-key"),
		503,
		promptv1.CodeReleaseOutcomeUnknown,
	)
	expire(promptv1.AliasPreview)
	reconcile()
	expectCode(t, transition(promptv1.AliasPreview, "no-effect", "writer-key"), 409, promptv1.CodeRevisionConflict)

	peer.mu.Lock()
	peer.putMode = "conflict"
	peer.mu.Unlock()
	expectCode(t, transition(promptv1.AliasPreview, "conflict", "writer-key"), 409, promptv1.CodeRevisionConflict)
	expectCode(t, transition(promptv1.AliasPreview, "conflict", "writer-key"), 409, promptv1.CodeRevisionConflict)

	peer.mu.Lock()
	peer.putMode = "jumped"
	peer.mu.Unlock()
	expectCode(
		t,
		transition(promptv1.AliasPreview, "jumped", "writer-key"),
		503,
		promptv1.CodeReleaseOutcomeUnknown,
	)
	expire(promptv1.AliasPreview)
	reconcile()
	latest := audits(promptv1.AliasPreview)[0]
	if latest.Status != promptv1.ReleaseStatusUnknown {
		t.Fatalf("unexpected audit %+v", latest)
	}
	reconcile()
	if again := audits(promptv1.AliasPreview)[0]; again.Status != promptv1.ReleaseStatusUnknown {
		t.Fatal("unknown audit was rewritten")
	}
	expectCode(
		t,
		transition(promptv1.AliasPreview, "blocked", "writer-key"),
		503,
		promptv1.CodeReleaseOutcomeUnknown,
	)
	resolvePath := path + "/audits/" + latest.ID.String() + "/resolve"
	resolve := map[string]any{
		"reason":         "checked artifact audit log",
		"resolvedStatus": promptv1.ReleaseStatusFailed,
	}
	expectAuthCode(
		t,
		requestHTTP(router, "POST", resolvePath, "writer-key", "review", resolve),
		403,
		promptv1.CodeAccessDenied,
	)
	finished := expect[promptv1.ReleaseAudit](
		t,
		requestHTTP(router, "POST", resolvePath, "admin-key", "review", resolve),
		200,
	)
	same := expect[promptv1.ReleaseAudit](
		t,
		requestHTTP(router, "POST", resolvePath, "admin-key", "review", resolve),
		200,
	)
	if finished.Status != promptv1.ReleaseStatusFailed || finished.ResolvedAt == nil ||
		!finished.ResolvedAt.Equal(*same.ResolvedAt) ||
		finished.ResolutionReason == "" {
		t.Fatalf("manual resolution %+v / %+v", finished, same)
	}
	expectCode(t, requestHTTP(router, "POST", resolvePath, "admin-key", "review", map[string]any{
		"reason": "different", "resolvedStatus": promptv1.ReleaseStatusFailed,
	}), 409, promptv1.CodeIdempotentParameterMismatch)
	peer.mu.Lock()
	peer.putMode = ""
	peer.mu.Unlock()
	expect[promptv1.ReleaseAudit](t, transition(promptv1.AliasPreview, "unlocked", "writer-key"), 200)
	first := expect[promptv1.ListAuditsResponse](
		t,
		requestHTTP(router, "GET", path+"/audits?limit=1", "writer-key", "", nil),
		200,
	)
	if first.NextCursor == "" {
		t.Fatal("missing audit cursor")
	}
	second := expect[promptv1.ListAuditsResponse](
		t,
		requestHTTP(router, "GET", path+"/audits?limit=1&cursor="+first.NextCursor, "writer-key", "", nil),
		200,
	)
	if len(second.Items) != 1 || first.Items[0].ID == second.Items[0].ID {
		t.Fatal("invalid audit pagination")
	}
}

func TestAbortErrorDefaultInternalError(t *testing.T) {
	core.SetMode(core.TestMode)
	router := core.NewEngine()
	router.GET("/boom", func(c *core.Context) {
		abortError(c, errors.New("unexpected database failure"))
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	router.ServeHTTP(rec, req)
	expectCode(t, rec, http.StatusInternalServerError, promptv1.CodeInternalError)
}
