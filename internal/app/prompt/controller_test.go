package prompt

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	av "github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	tv "github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/server-go/constants"
	"github.com/FlyTOmeLight/server-go/db"
	_ "github.com/FlyTOmeLight/server-go/db/postgres"
	servermiddleware "github.com/FlyTOmeLight/server-go/middleware"
	core "github.com/FlyTOmeLight/server-go/pkg"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	"github.com/FlyTOmeLight/prompt-studio/internal/schema"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	v1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

type data = map[string]any

type reqFn func(m, p string, b any, ks ...string) *httptest.ResponseRecorder

func rd[T any](t *testing.T, w *httptest.ResponseRecorder, st int) (out T) {
	t.Helper()
	if w.Code != st {
		t.Fatalf("HTTP %d, want %d: %s", w.Code, st, w.Body)
	}
	if st != 204 && json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatal(w.Body.String())
	}
	return out
}

func dec[T any](r *http.Request) (v T) { _ = json.NewDecoder(r.Body).Decode(&v); return }

func TestPromptStudio(t *testing.T) {
	eq := func(ok bool, a ...any) {
		t.Helper()
		if !ok {
			t.Fatal(a...)
		}
	}
	bad := func(w *httptest.ResponseRecorder, st int, code string) data {
		t.Helper()
		o := rd[data](t, w, st)
		id, _ := o["requestId"].(string)
		eq(o["code"] == code && o["statusCode"] == float64(st) && id != "", w.Body.String(), code)
		d, _ := o["details"].(map[string]any)
		return d
	}
	dsn := cmp.Or(os.Getenv("TEST_DATABASE_URL"), os.Getenv("PROMPT_STUDIO_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	open := func(u string) *gorm.DB {
		d, e := db.NewDB(t.Context(), &db.Config{Driver: db.DriverPostgreSQL, DSN: u})
		eq(e == nil, e)
		p, _ := d.DB()
		t.Cleanup(func() { _ = p.Close() })
		return d
	}
	admDB, ns := open(dsn), "ps_"+strings.ReplaceAll(uuid.NewString(), "-", "")
	eq(admDB.Exec("CREATE SCHEMA "+ns).Error == nil)
	t.Cleanup(func() { eq(admDB.Exec("DROP SCHEMA "+ns+" CASCADE").Error == nil) })
	sep := map[bool]string{false: "?", true: "&"}[strings.Contains(dsn, "?")]
	d := open(dsn + sep + "search_path=" + ns)
	eq(schema.Init(t.Context(), d) == nil)

	wrJ := func(w http.ResponseWriter, st int, v any) {
		w.Header().Set(constants.HeaderContentType, "application/json")
		w.WriteHeader(st)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	srv := func(h http.HandlerFunc) string { s := httptest.NewServer(h); t.Cleanup(s.Close); return s.URL }
	tURL := srv(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/scope/resolve":
			in := dec[tv.ResolveScopeRequest](r)
			switch in.APIKey {
			case "down-key":
				wrJ(w, 503, data{"code": "Unavailable", "message": "down", "statusCode": 503})
			case "":
				wrJ(w, 401, data{"code": "Unauthorized", "message": "unauth", "statusCode": 401})
			default:
				u := strings.TrimSuffix(in.APIKey, "-key")
				wrJ(w, 200, tv.ResolveScopeResponse{
					TenantID: in.TenantID, ProjectID: in.ProjectID, UserID: u,
					Principal: &tv.Principal{ID: u}, OwnershipState: "active",
				})
			}
		default:
			in := dec[tv.CheckAccessRequest](r)
			mem := in.ProjectID != "restricted" && (in.UserID != "revoked" || in.ProjectID != "")
			ok := in.UserID == "admin" ||
				mem && (in.Action == tv.AccessRead || in.ProjectID != "" && in.Action == tv.AccessWrite)
			wrJ(w, 200, tv.CheckAccessResponse{Allowed: ok, TenantID: in.TenantID, ProjectID: in.ProjectID})
		}
	})
	ten, e := tv.New(tv.Config{Endpoint: tURL, ServiceAPIKey: strings.Repeat("t", 32)})
	eq(e == nil, e)
	t.Cleanup(func() { _ = ten.Close() })

	var mu sync.Mutex
	var dr av.DraftResponse
	var alMode, rejCode, failAl string
	var arRead, rejSt int
	var failGet, aliasPut atomic.Int32
	var hook func(*http.Request)
	as, vs := map[string]av.ArtifactResponse{}, map[string][]av.VersionResponse{}
	als := map[string]av.AliasResponse{}
	peer := func(st int, code, mode, fail string, ar int) {
		mu.Lock()
		rejSt, rejCode, alMode, failAl, arRead, hook = st, code, mode, fail, ar, nil
		failGet.Store(0)
		aliasPut.Store(0)
		mu.Unlock()
	}
	aURL := srv(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		h := hook
		mu.Unlock()
		if h != nil {
			h(r)
		}
		mu.Lock()
		defer mu.Unlock()
		fail := func(st int, c string) { wrJ(w, st, data{"code": c, "message": c, "statusCode": st}) }
		findV := func(id, it string) *av.VersionResponse {
			if n, _ := strconv.Atoi(strings.TrimPrefix(it, "v")); n >= 1 && n <= len(vs[id]) {
				return &vs[id][n-1]
			}
			return nil
		}
		proj, qv := r.Header.Get(constants.HeaderProjectID), r.URL.Query()
		if rejSt != 0 {
			fail(rejSt, rejCode)
			return
		}
		if r.URL.Path == "/v1/artifacts" {
			in := dec[av.CreateArtifactRequest](r)
			uri := "artifact://tenant" + map[bool]string{true: "/projects/" + proj}[proj != ""]
			a := av.ArtifactResponse{ID: in.Name, TenantID: "tenant", ProjectID: in.ProjectID}
			a.Type, a.Name, a.VersionScheme = in.Type, in.Name, in.VersionScheme
			a.State, a.ArtifactURI = av.ArtifactActive, uri+"/artifacts/"+in.Type+"/"+in.Name
			as[in.Name] = a
			wrJ(w, 201, a)
			return
		}
		path, isRes := strings.TrimPrefix(r.URL.Path, "/v1/artifacts/"), r.URL.Path == "/v1/resolve"
		if isRes {
			_, tail, _ := strings.Cut(dec[av.ResolveRequest](r).URI, "/artifacts/")
			_, path, _ = strings.Cut(tail, "/")
		}
		id, tail, _ := strings.Cut(path, "/")
		res, item, _ := strings.Cut(tail, "/")
		a, ok := as[id]
		al := als[id+"/"+item]
		switch {
		case !ok:
			fail(404, av.CodeResourceNotFound)
		case !sameProject(a.ProjectID, proj):
			fail(403, av.CodeScopeMismatch)
		case isRes:
			v := findV(id, item)
			if al.Target != nil {
				v = findV(id, al.Target.ID)
			}
			wrJ(w, 200, av.ResolveResponse{Artifact: a, Version: v})
		case res == "archive" || res == "":
			if arRead--; res == "archive" || arRead == 0 {
				a.State, a.UpdatedAt = av.ArtifactArchived, time.Now().UTC().Truncate(time.Microsecond)
				as[id] = a
			}
			wrJ(w, 200, a)
		case res == "drafts" && r.Method == "POST":
			in := dec[av.CreateDraftRequest](r)
			dr.ID, dr.ArtifactID, dr.Revision = in.RequestKey, id, 1
			dr.Payload, dr.Annotations = in.Payload, in.Annotations
			wrJ(w, 201, dr)
		case res == "drafts" && item == "":
			eq(qv.Get("limit") == "20", qv.Get("limit"))
			wrJ(w, 200, av.ListDraftsResponse{Items: []av.DraftSummary{dr.DraftSummary}})
		case res == "drafts" && (dr.ID != item || dr.ArtifactID != id):
			fail(404, "DraftNotFound")
		case res == "drafts" && r.Method == "GET":
			wrJ(w, 200, dr)
		case res == "drafts" && r.Method == "DELETE" && qv.Get("expectedRevision") == strconv.FormatInt(dr.Revision, 10):
			dr = av.DraftResponse{}
			wrJ(w, 204, nil)
		case res == "drafts" && r.Method == "PUT":
			in := dec[av.UpdateDraftRequest](r)
			if in.ExpectedRevision == nil || *in.ExpectedRevision != dr.Revision {
				fail(409, av.CodeRevisionConflict)
			} else {
				dr.Revision++
				dr.Payload, dr.Annotations = in.Payload, in.Annotations
				wrJ(w, 200, av.UpdateDraftResponse{AppliedRevision: dr.Revision, Draft: dr})
			}
		case res == "drafts":
			fail(409, av.CodeRevisionConflict)
		case res == "versions" && item != "":
			wrJ(w, 200, findV(a.ID, item))
		case res == "versions" && r.Method == "POST":
			in, n := dec[av.CreateVersionRequest](r), len(vs[a.ID])+1
			vid := "v" + strconv.Itoa(n)
			v := av.VersionResponse{Payload: in.Payload, Annotations: in.Annotations}
			v.ID, v.ArtifactID, v.Sequence, v.State = vid, a.ID, int64(n), av.VersionReady
			v.VersionURI = a.ArtifactURI + "/versions/" + vid
			vs[a.ID] = append(vs[a.ID], v)
			wrJ(w, 201, v)
		case res == "versions":
			list, num := av.ListVersionsResponse{Items: []av.VersionResponse{}}, qv.Get("number")
			for _, v := range slices.Backward(vs[a.ID]) {
				if num == "" || num == strconv.FormatInt(v.Sequence, 10) {
					list.Items = append(list.Items, v)
				}
			}
			wrJ(w, 200, list)
		case res == "aliases" && r.Method == "GET" && failAl == item:
			failGet.Add(1)
			fail(503, "Unavailable")
		case res == "aliases" && r.Method == "GET" && al.Revision == 0:
			fail(404, "AliasNotFound")
		case res == "aliases" && r.Method == "GET":
			wrJ(w, 200, al)
		case res == "aliases":
			aliasPut.Add(1)
			in := dec[av.PutAliasRequest](r)
			if in.ExpectedRevision == nil || *in.ExpectedRevision != al.Revision {
				fail(409, av.CodeRevisionConflict)
			} else {
				if v := findV(id, in.VersionID); v != nil && alMode != "not-applied" {
					al.ArtifactID, al.Name, al.Target = id, item, &v.VersionIdentity
					al.Revision += map[string]int64{"": 1, "applied": 1, "jumped": 2}[alMode]
					als[id+"/"+item] = al
				}
				if alMode == "" {
					wrJ(w, 200, al)
				} else {
					fail(503, av.CodeOperationOutcomeUnknown)
				}
			}
		default:
			fail(404, "VersionNotFound")
		}
	})
	art, e := client.NewArtifact(client.ArtifactConfig{Endpoint: aURL, ServiceAPIKey: "k"})
	eq(e == nil, e)
	t.Cleanup(func() { _ = art.Close() })
	core.SetMode(core.TestMode)
	rt, svc := core.NewEngine(), NewService(d, ten, art, nil, nil)
	rt.Use(servermiddleware.RequestID())
	NewController(svc).RegisterRoutes(rt.Group(""))

	const base = "/v1/prompts"
	scope := func(actor, proj string) reqFn {
		return func(m, p string, b any, ks ...string) *httptest.ResponseRecorder {
			raw, _ := json.Marshal(b)
			r := httptest.NewRequest(m, p, bytes.NewReader(raw))
			r.Header.Set(constants.HeaderContentType, "application/json")
			r.Header.Set(constants.HeaderAuthorization, "Bearer "+actor+"-key")
			r.Header.Set(constants.HeaderTenantID, "tenant")
			if proj != "" {
				r.Header.Set(constants.HeaderProjectID, proj)
			}
			for _, k := range ks {
				r.Header.Add(v1.HeaderIdempotencyKey, k)
			}
			w := httptest.NewRecorder()
			rt.ServeHTTP(w, r)
			return w
		}
	}
	mk := func(fn reqFn, key, name, kind string) (v1.AssetResponse, string) {
		in := data{"name": name, "kind": "snippet"}
		if kind != "snippet" {
			in["kind"], in["promptType"] = "prompt", kind
		}
		a := rd[v1.AssetResponse](t, fn("POST", base, in, key), 201)
		return a, base + "/" + a.ID.String()
	}
	src := func(tmpl, sn string, vars ...string) data {
		pr := data{}
		for _, n := range vars {
			pr[n] = data{"type": "string"}
		}
		vsc := data{"type": "object", "properties": pr, "required": append([]string{}, vars...)}
		o := data{"body": data{"template": tmpl}, "variablesSchema": vsc}
		if sn != "" {
			o["snippets"] = data{"rules": data{"artifactURI": sn}}
		}
		return o
	}
	pub := func(fn reqFn, p, k string, b data) v1.ProjectVersion {
		return rd[v1.PublishVersionResponse](t, fn("POST", p+"/versions", b, k), 201).Version
	}

	// 0. All 29 routes enforce auth before business logic
	routes := rt.Routes()
	eq(len(routes) == 29, len(routes))
	hdrs := [3]string{constants.HeaderAuthorization, constants.HeaderTenantID, constants.HeaderProjectID}
	for _, route := range routes {
		ep := strings.NewReplacer(":id", "1", ":draftID", "1", ":number", "1", ":alias", "production", ":auditID", "1").
			Replace(route.Path)
		for _, tc := range [][4]string{
			{"", "tenant", "project", "401"},
			{"Bearer writer-key", "", "project", "400"},
			{"Bearer writer-key", "tenant", "restricted", "403"},
			{"Bearer down-key", "tenant", "project", "503"},
		} {
			req := httptest.NewRequest(route.Method, ep, nil)
			for i, h := range hdrs {
				if tc[i] != "" {
					req.Header.Set(h, tc[i])
				}
			}
			rec := httptest.NewRecorder()
			rt.ServeHTTP(rec, req)
			eq(strconv.Itoa(rec.Code) == tc[3], route.Method, ep, rec.Code, tc[3])
		}
	}

	// 1. Assets CRUD, idempotency, filter, archive
	w, adm := scope("writer", "project"), scope("admin", "project")
	a, p := mk(w, "create", "Support.V1", "text")
	dup := data{"kind": "prompt", "promptType": "text", "name": "support.v1"}
	for _, ks := range [][]string{nil, {""}, {" \t "}, {"a", "b"}, {strings.Repeat("片", 65)}, {"\xff"}} {
		bad(w("POST", base, dup, ks...), 400, v1.CodeInvalidParameter)
	}
	bad(w("POST", base, dup, "dup"), 409, v1.CodeResourceAlreadyExists)
	bad(w("PATCH", p, data{"prodRequireAdmin": true}), 403, v1.CodeForbiddenManageRequired)
	bad(w("PATCH", p, data{"prodRequireEval": true}), 403, v1.CodeForbiddenManageRequired)
	pt := data{"name": "Support.Current", "prodRequireAdmin": true, "labels": data{"team": "s"}}
	up := rd[v1.AssetResponse](t, adm("PATCH", p, pt), 200)
	eq(up.Name == "Support.Current" && up.Labels["team"] == "s" && up.ProdRequireAdmin)
	mk(w, strings.Repeat("片", 64), "Support.Chat", "chat")
	mk(w, "snippet-cur", "Support.Current", "snippet")
	ls := func(q string) v1.ListAssetsResponse {
		return rd[v1.ListAssetsResponse](t, w("GET", base+"?"+q, nil), 200)
	}
	p1 := ls("kind=prompt&limit=1")
	p2 := ls("kind=prompt&limit=1&cursor=" + url.QueryEscape(p1.NextCursor))
	flt := ls("kind=prompt&promptType=text&query=CURRENT")
	eq(p1.NextCursor != "" && p1.Items[0].ID != p2.Items[0].ID && len(flt.Items) == 1 && flt.Items[0].ID == a.ID)
	bad(w("POST", p+"/archive", nil, "ar"), 403, v1.CodeAccessDenied)
	ar := rd[v1.AssetResponse](t, adm("POST", p+"/archive", nil, "ar"), 200)
	ar2 := rd[v1.AssetResponse](t, adm("POST", p+"/archive", nil, "ar"), 200)
	eq(ar.ArchivedAt != nil && ar2.ArchivedAt != nil && ar.ArchivedAt.Equal(*ar2.ArchivedAt))
	eq(len(ls("promptType=text").Items) == 0 && len(ls("promptType=text&includeArchived=true").Items) == 1)

	// 2. Drafts, upstream errors, publish replay, resolve & chat render
	_, tp := mk(w, "text", "Text", "text")
	drp, vsp := tp+"/drafts", tp+"/versions"
	dr1 := rd[v1.DraftResponse](t, w("POST", drp, data{"promptSource": src("", "")}, "b"), 201)
	for _, ep := range []string{vsp, tp + "/render"} {
		in := data{"draftID": dr1.DraftID, "expectedDraftRevision": dr1.Revision}
		eq(bad(w("POST", ep, in, "b"), 400, v1.CodeInvalidParameter)["field"] == "body.template")
	}
	dp := drp + "/" + dr1.DraftID
	eq(rd[v1.DraftResponse](t, w("GET", dp, nil), 200).CreatedBy == "writer")
	for _, tc := range [][4]any{
		{401, 503, "AUTH_REQUIRED", v1.CodeArtifactStoreUnavailable},
		{410, 404, av.CodeDraftDeleted, v1.CodeResourceNotFound},
		{409, 409, av.CodeArtifactNameConflict, v1.CodeResourceAlreadyExists},
		{409, 409, av.CodeArtifactArchived, v1.CodeArtifactArchived},
		{409, 409, "IdempotencyKeyConflict", v1.CodeIdempotentParameterMismatch},
	} {
		peer(tc[0].(int), tc[2].(string), "", "", 0)
		bad(w("GET", dp, nil), tc[1].(int), tc[3].(string))
	}
	peer(0, "", "", "", 0)
	di := rd[v1.ListDraftsResponse](t, w("GET", drp+"?limit=100", nil), 200).Items
	eq(len(di) == 1 && di[0].CreatedBy == "writer")
	upd := data{"promptSource": src("Hi {{name}}", "", "name"), "expectedRevision": 2}
	bad(w("PUT", dp, upd, "stale"), 409, v1.CodeRevisionConflict)
	upd["expectedRevision"] = 1
	eq(rd[v1.DraftResponse](t, w("PUT", dp, upd, "edit"), 200).Revision == 2)
	ren := data{"draftID": dr1.DraftID, "variables": data{"name": "Ada"}}
	txt := rd[v1.RenderResponse](t, w("POST", tp+"/render", ren), 200)
	eq(txt.SystemPrompt != nil && *txt.SystemPrompt == "Hi Ada" && txt.VariablesDigest != "")
	ren["variables"] = data{"name": 42}
	bad(w("POST", tp+"/render", ren), 400, v1.CodeInvalidPromptVariables)
	bad(w("DELETE", dp, data{"expectedRevision": 2}), 400, v1.CodeInvalidParameter)
	bad(w("DELETE", dp+"?expectedRevision=1", nil), 409, v1.CodeRevisionConflict)
	fd := data{"draftID": dr1.DraftID, "expectedDraftRevision": 2, "commitMessage": "init"}
	pv := rd[v1.PublishVersionResponse](t, w("POST", vsp, fd, "pub"), 201)
	bad(w("GET", dp, nil), 404, v1.CodeResourceNotFound)
	rep := rd[v1.PublishVersionResponse](t, w("POST", vsp, fd, "pub"), 201)
	eq(rep.Version.VersionID == pv.Version.VersionID && !rep.DraftRetained)
	fd["commitMessage"] = "changed"
	bad(w("POST", vsp, fd, "pub"), 409, v1.CodeIdempotentParameterMismatch)
	cl := rd[v1.DraftResponse](t, w("POST", drp, data{"sourceVersionNumber": 1}, "cl"), 201)
	eq(cl.PromptSource.Body.Template == "Hi {{name}}")
	rd[any](t, w("DELETE", drp+"/"+cl.DraftID+"?expectedRevision=1", nil), 204)
	sel, resP := data{"versionNumber": 1}, tp+"/resolve"
	eq(rd[v1.ProjectVersion](t, w("POST", resP, sel), 200).VersionURI == pv.Version.VersionURI)
	gr := w("GET", resP+"?version=1", data{"versionNumber": 999})
	eq(rd[v1.ProjectVersion](t, gr, 200).VersionURI == pv.Version.VersionURI)
	bad(w("GET", resP, sel), 400, v1.CodeInvalidParameter)
	_, chat := mk(w, "chat", "Chat", "chat")
	cs := src("", "", "name")
	m1 := data{"role": "system", "template": "Hi {{name}}"}
	m2 := data{"role": "placeholder", "name": "history", "required": true}
	cs["body"] = data{"messages": []data{m1, m2}}
	pub(w, chat, "pub", data{"promptSource": cs})
	cb := data{"versionNumber": 1, "variables": data{"name": "Ada"}}
	eq(bad(w("POST", chat+"/render", cb), 400, v1.CodeInvalidPromptVariables)["field"] == "placeholders.history")
	cb["placeholders"] = data{"history": []data{{"role": "user", "content": "Earlier"}}}
	m := rd[v1.RenderResponse](t, w("POST", chat+"/render", cb), 200).Messages
	eq(m != nil && len(*m) == 2 && (*m)[0].Content == "Hi Ada" && (*m)[1].Content == "Earlier")

	// 3. Scopes, historical snippet UUIDv8 & cross-scope dependencies
	tenS, resAdm := scope("admin", ""), scope("admin", "restricted")
	pa, pp := mk(w, "prompt", "Support", "text")
	sh, shp := mk(tenS, "prompt", "Support", "text")
	_, hp := mk(resAdm, "prompt", "Support", "text")
	eq(sh.ProjectID == nil && pa.ProjectID != nil && *pa.ProjectID == "project" && sh.ID != pa.ID)
	bad(w("GET", shp, nil), 404, v1.CodeResourceNotFound)
	bad(tenS("GET", pp, nil), 404, v1.CodeResourceNotFound)
	eq(len(rd[v1.ListAssetsResponse](t, tenS("GET", base, nil), 200).Items) == 1)
	sn, lp := mk(w, "snippet", "Rules", "snippet")
	eq(sn.ID.String() == "d3fd09bf-083c-8af4-bbd1-c28fdace19f4", sn.ID)
	_, sp := mk(tenS, "snippet", "Rules", "snippet")
	rules := data{"snippetSource": data{"content": "Be concise.", "category": "guardrail"}}
	lURI, sURI := pub(w, lp, "p", rules).VersionURI, pub(tenS, sp, "p", rules).VersionURI
	with := func(u string) data { return data{"promptSource": src("{{> rules}} Hi", u)} }
	for _, u := range []string{lURI, strings.Replace(sURI, "://tenant/", "://other/", 1)} {
		bad(tenS("POST", shp+"/versions", with(u), "x"), 400, v1.CodeSnippetReferenceInvalid)
	}
	bad(scope("revoked", "project")("POST", pp+"/versions", with(sURI), "d"), 403, v1.CodeSnippetAccessDenied)
	for i, c := range []reqFn{w, tenS, resAdm} {
		v := pub(c, []string{pp, shp, hp}[i], "first", with(sURI))
		eq(v.PromptPayload.CompiledTemplate == "Be concise. Hi")
	}
	v2 := pub(w, pp, "second", with(lURI))
	dq := d.Where("prompt_asset_id = ?", pa.ID)
	eq(dq.Delete(&table.PromptDependency{}).Error == nil)
	eq(len(rd[v1.ListVersionsResponse](t, w("GET", pp+"/versions", nil), 200).Items) == 2)
	var cnt int64
	eq(dq.Model(&table.PromptDependency{}).Count(&cnt).Error == nil && cnt == 2)
	eq(rd[v1.ProjectVersion](t, w("GET", pp+"/versions/2", nil), 200).VersionURI == v2.VersionURI)
	rd[any](t, w("POST", pp+"/aliases/staging/promote", data{"targetVersion": 1}, "rel"), 200)
	deps := rd[v1.DependentsResponse](t, scope("writer", "")("GET", sp+"/dependents", nil), 200)
	eq(len(deps.ActiveItems) == 1 && deps.ActiveItems[0].PromptAssetID == pa.ID)
	eq(len(deps.HistoricalItems) == 1 && deps.HistoricalItems[0].PromptAssetID == sh.ID)

	// 4. Release governance, compatibility gate, reconciliation & manual resolve
	_, rp := mk(w, "rel-asset", "Releases", "text")
	pub(w, rp, "v1", data{"promptSource": src("Hi", "")})
	pub(w, rp, "v2", data{"promptSource": src("Hi {{name}}", "", "name")})
	al, prod := rp+"/aliases/", rp+"/aliases/production/promote"
	v1b, v2b := data{"targetVersion": 1}, data{"targetVersion": 2}
	rd[any](t, adm("PATCH", rp, data{"prodRequireAdmin": true}), 200)
	bad(w("POST", prod, v1b, "gov"), 403, v1.CodeForbiddenManageRequired)
	r1 := rd[v1.ReleaseAudit](t, adm("POST", prod, v1b, "first"), 200)
	eq(rd[v1.ReleaseAudit](t, adm("POST", prod, v1b, "first"), 200).ID == r1.ID)
	bad(adm("POST", prod, v2b, "first"), 409, v1.CodeIdempotentParameterMismatch)
	rd[any](t, adm("PATCH", rp, data{"prodRequireAdmin": false}), 200)
	for _, env := range []string{"staging", "preview"} {
		rd[any](t, w("POST", al+env+"/promote", v1b, "first"), 200)
		rd[any](t, w("POST", al+env+"/promote", v2b, "break"), 200)
	}
	eq(!rd[v1.CompatibilityResponse](t, w("POST", al+"production/compatibility", v2b), 200).Compatible)
	bc, _ := bad(w("POST", prod, v2b, "break"), 409, v1.CodeSchemaIncompatible)["breakingChanges"].([]any)
	eq(len(bc) > 0)
	frc := data{"targetVersion": 2, "force": true}
	bad(adm("POST", prod, frc, "frc"), 400, v1.CodeInvalidParameter)
	frc["reason"] = "migration"
	bad(w("POST", prod, frc, "frc"), 403, v1.CodeForbiddenManageRequired)
	rd[any](t, adm("POST", prod, frc, "frc"), 200)
	undo, rb := data{"targetVersion": 1, "reason": "revert", "force": true}, al+"production/rollback"
	last := rd[v1.ReleaseAudit](t, adm("POST", rb, undo, "undo"), 200)
	eq(rd[v1.ReleaseAudit](t, adm("POST", rb, undo, "undo"), 200).ID == last.ID)
	undo["reason"] = "diff"
	bad(adm("POST", rb, undo, "undo"), 409, v1.CodeIdempotentParameterMismatch)
	ai := rd[v1.ListAliasesResponse](t, w("GET", rp+"/aliases", nil), 200).Items
	eq(ai[2].UpdatedAt != nil && last.ResolvedAt != nil && ai[2].UpdatedAt.Equal(*last.ResolvedAt))

	_, recP := mk(w, "rec", "Reconcile", "text")
	pub(w, recP, "pub", data{"promptSource": src("Hi", "")})
	latest := func(env string) v1.ReleaseAudit {
		return rd[v1.ListAuditsResponse](t, w("GET", recP+"/audits?limit=1&alias="+env, nil), 200).Items[0]
	}
	const expIn = "UPDATE prompt_release_audits SET lease_until = now() - ?::interval WHERE id = ?"
	for i, env := range []string{"staging", "preview", "production"} {
		mode := []string{"applied", "not-applied", "jumped"}[i]
		st := []v1.ReleaseStatus{v1.ReleaseStatusSucceeded, v1.ReleaseStatusFailed, v1.ReleaseStatusUnknown}[i]
		peer(0, "", mode, "", 0)
		bad(w("POST", recP+"/aliases/"+env+"/promote", v1b, "lose"), 503, v1.CodeReleaseOutcomeUnknown)
		bad(adm("POST", recP+"/archive", nil, "p"), 409, v1.CodeReleaseOperationPending)
		eq(svc.ReconcileExpired(t.Context()) == nil)
		pend := latest(env)
		eq(pend.Status == v1.ReleaseStatusPending && d.Exec(expIn, "1s", pend.ID).Error == nil)
		eq(svc.ReconcileExpired(t.Context()) == nil && latest(env).Status == st)
	}
	resEP := recP + "/audits/" + latest("production").ID.String() + "/resolve"
	man := data{"reason": "verified", "resolvedStatus": "failed"}
	bad(w("POST", resEP, man, "m"), 403, v1.CodeAccessDenied)
	res := rd[v1.ReleaseAudit](t, adm("POST", resEP, man, "m"), 200)
	eq(res.Status == v1.ReleaseStatusFailed && res.ResolutionReason == "verified")
	eq(rd[v1.ReleaseAudit](t, adm("POST", resEP, man, "m"), 200).ID == res.ID)
	man["reason"] = "other"
	bad(adm("POST", resEP, man, "m"), 409, v1.CodeIdempotentParameterMismatch)

	// 5. Reconcile GetAlias 3x error retries without blocking same-batch success
	peer(0, "", "applied", "", 0)
	bad(w("POST", recP+"/aliases/staging/promote", v1b, "fail3"), 503, v1.CodeReleaseOutcomeUnknown)
	bad(w("POST", recP+"/aliases/preview/promote", v1b, "ok1"), 503, v1.CodeReleaseOutcomeUnknown)
	stPend, pvPend := latest("staging"), latest("preview")
	eq(d.Exec(expIn, "2s", stPend.ID).Error == nil && d.Exec(expIn, "1s", pvPend.ID).Error == nil)
	peer(0, "", "", "staging", 0)
	wants := [3]v1.ReleaseStatus{v1.ReleaseStatusPending, v1.ReleaseStatusPending, v1.ReleaseStatusUnknown}
	for i := range 3 {
		eq(svc.ReconcileExpired(t.Context()) == nil)
		eq(latest("staging").Status == wants[i] && latest("preview").Status == v1.ReleaseStatusSucceeded)
	}
	eq(latest("staging").LeaseUntil == nil && failGet.Load() == 3)
	stRes := recP + "/audits/" + stPend.ID.String() + "/resolve"
	rd[v1.ReleaseAudit](t, adm("POST", stRes, data{"reason": "ok", "resolvedStatus": "succeeded"}, "ok"), 200)

	// 6. Concurrent prodRequireAdmin flip, archive-vs-release, same-name create cleanup & remote archive
	peer(0, "", "", "", 0)
	runRace := func(n int32, m, suf string, mid func(), bg ...func()) {
		hit, goCh := make(chan struct{}), make(chan struct{})
		rel := sync.OnceFunc(func() { close(goCh) })
		var cnt atomic.Int32
		mu.Lock()
		hook = func(r *http.Request) {
			if r.Method == m && strings.HasSuffix(r.URL.Path, suf) {
				if c := cnt.Add(1); c <= n {
					if c == n {
						close(hit)
					}
					select {
					case <-goCh:
					case <-r.Context().Done():
					}
				}
			}
		}
		mu.Unlock()
		var wg sync.WaitGroup
		defer wg.Wait()
		defer rel()
		for _, fn := range bg {
			wg.Go(fn)
		}
		select {
		case <-hit:
		case <-time.After(5 * time.Second):
			t.Fatal("race hook timeout")
		}
		if mid != nil {
			mid()
		}
	}
	var promRec, admRec, arRec, rA, rB *httptest.ResponseRecorder
	preAud := len(rd[v1.ListAuditsResponse](t, w("GET", rp+"/audits", nil), 200).Items)
	flip := func() { rd[v1.AssetResponse](t, adm("PATCH", rp, data{"prodRequireAdmin": true}), 200) }
	runRace(1, "GET", "/aliases/production", flip, func() { promRec = w("POST", prod, v1b, "race-p") })
	bad(promRec, 403, v1.CodeForbiddenManageRequired)
	eq(len(rd[v1.ListAuditsResponse](t, w("GET", rp+"/audits", nil), 200).Items) == preAud)
	rd[v1.AssetResponse](t, adm("PATCH", rp, data{"prodRequireAdmin": false}), 200)
	peer(0, "", "", "", 0)
	runRace(1, "GET", "/aliases/production", flip, func() { admRec = adm("POST", prod, v1b, "race-ok") })
	eq(rd[v1.ReleaseAudit](t, admRec, 200).Status == v1.ReleaseStatusSucceeded && aliasPut.Load() == 1)
	eq(len(rd[v1.ListAuditsResponse](t, w("GET", rp+"/audits", nil), 200).Items) == preAud+1)
	blockRel := func() { bad(adm("POST", prod, v1b, "while-ar"), 409, v1.CodeReleaseOperationPending) }
	runRace(1, "POST", "/archive", blockRel, func() { arRec = adm("POST", rp+"/archive", nil, "race-ar") })
	eq(rd[v1.AssetResponse](t, arRec, 200).ArchivedAt != nil)
	mu.Lock()
	preAs := maps.Clone(as)
	mu.Unlock()
	runRace(2, "POST", "/v1/artifacts", nil,
		func() { rA = w("POST", base, data{"name": "RaceDup", "kind": "prompt", "promptType": "text"}, "rk1") },
		func() { rB = w("POST", base, data{"name": "racedup", "kind": "prompt", "promptType": "text"}, "rk2") })
	eq((rA.Code == 201 && rB.Code == 409) || (rA.Code == 409 && rB.Code == 201), rA.Code, rB.Code)
	win := map[bool]*httptest.ResponseRecorder{true: rA, false: rB}[rA.Code == 201]
	winID := rd[v1.AssetResponse](t, win, 201).ArtifactID
	mu.Lock()
	loserArch := false
	for k, a := range as {
		if _, old := preAs[k]; !old && k != winID {
			loserArch = a.State == av.ArtifactArchived
		}
	}
	eq(as[winID].State == av.ArtifactActive && loserArch)
	mu.Unlock()

	peer(0, "", "", "", 2)
	bad(w("POST", recP+"/aliases/staging/promote", v1b, "ra"), 409, v1.CodeArtifactArchived)
	eq(latest("staging").Status == v1.ReleaseStatusFailed)
	eq(rd[v1.AssetResponse](t, w("GET", recP, nil), 200).ArchivedAt != nil)

	peer(0, "", "", "", 0)
	gate := data{"name": "Gated", "kind": "prompt", "promptType": "text", "prodRequireEval": true}
	bad(w("POST", base, gate, "create-gated"), 403, v1.CodeForbiddenManageRequired)
	_, snippetPath := mk(adm, "plain-snippet", "PlainSnippet", "snippet")
	rd[v1.AssetResponse](t, adm("PATCH", snippetPath, data{"description": "unchanged gate"}), 200)
	for _, flag := range []bool{true, false} {
		bad(
			adm(
				"POST",
				base,
				data{"name": "NoGate", "kind": "snippet", "prodRequireEval": flag},
				"snippet-gate-"+strconv.FormatBool(flag),
			),
			400,
			v1.CodeInvalidParameter,
		)
		bad(adm("PATCH", snippetPath, data{"prodRequireEval": flag}), 400, v1.CodeInvalidParameter)
	}
	gated := rd[v1.AssetResponse](t, adm("POST", base, gate, "create-gated"), 201)
	eq(gated.ProdRequireEval)
	gp := base + "/" + gated.ID.String()
	pub(w, gp, "old", data{"promptSource": src("Old", "")})
	pub(w, gp, "new", data{"promptSource": src("New", "")})
	promote := gp + "/aliases/production/promote"
	bad(w("POST", promote, v2b, "gate"), 409, v1.CodeEvalGateFailed)
	forced := data{"targetVersion": 1, "force": true, "reason": "emergency"}
	bad(w("POST", promote, forced, "force"), 403, v1.CodeForbiddenManageRequired)
	bad(adm("POST", promote, data{"targetVersion": 1, "force": true}, "force"), 400, v1.CodeInvalidParameter)
	bypass := rd[v1.ReleaseAudit](t, adm("POST", promote, forced, "force"), 200)
	eq(bypass.EvalRunID == nil && bypass.Force)
	rollback := gp + "/aliases/production/rollback"
	rd[v1.ReleaseAudit](t, w("POST", gp+"/aliases/staging/promote", v2b, "stage-v2"), 200)
	puts := aliasPut.Load()
	bad(
		w("POST", rollback, data{"targetVersion": 2, "reason": "not live"}, "never-live"),
		409,
		v1.CodeEvalGateFailed,
	)
	bad(
		adm("POST", rollback, data{"targetVersion": 2, "reason": "override", "force": true}, "force-rollback"),
		409,
		v1.CodeEvalGateFailed,
	)
	eq(aliasPut.Load() == puts, "rollback bypassed production gate")
	evals := gp + "/versions/2/evals"
	golden := evals + "/golden"
	const pg = "/v1/playground/run"
	targets := []data{
		{"assetID": gated.ID, "versionNumber": 2},
		{
			"promptType": "chat",
			"promptSource": data{
				"body":            data{"messages": []data{{"role": "user", "template": "Chat"}}},
				"variablesSchema": data{"type": "object"},
				"outputSchema":    data{"type": "object"},
			},
		},
	}
	bad(w("POST", pg, data{"targets": targets}), 503, v1.CodeLLMUnavailable)
	bad(w("POST", golden, data{}, "disabled"), 503, v1.CodeLLMUnavailable)
	var calls, structured atomic.Int32
	leaseCalls := make(chan chan struct{}, 1)
	started, finish := make(chan struct{}, 1), make(chan struct{})
	endpoint := srv(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		in := dec[data](r)
		if r.Header.Get("Authorization") != "Bearer stub" || r.URL.Path != "/v1/chat/completions" {
			t.Error("unexpected LLM request")
		}
		if in["model"] == "slow" {
			started <- struct{}{}
			select {
			case <-finish:
			case <-time.After(5 * time.Second):
				t.Error("timed out waiting for replay")
			}
		}
		if in["model"] == "lease" {
			resume := make(chan struct{})
			leaseCalls <- resume
			select {
			case <-resume:
			case <-time.After(5 * time.Second):
				t.Error("lease test did not release request")
			}
		}
		if in["model"] == "down" ||
			in["model"] == "partial" && in["messages"].([]any)[0].(data)["content"] == "New" {
			wrJ(w, 503, data{"error": "stub"})
			return
		}
		first := in["messages"].([]any)[0].(data)["content"]
		output := ` {"ok":"Yes"} `
		if first == "Old" {
			output = "no"
		}
		if first == "Chat" {
			f := in["response_format"].(data)
			if f["type"] == "json_schema" && f["json_schema"].(data)["strict"] == true {
				structured.Add(1)
			}
		}
		wrJ(
			w,
			200,
			data{
				"choices": []data{{"message": data{"content": output}, "finish_reason": "stop"}},
				"usage":   data{"prompt_tokens": 4, "completion_tokens": 2, "total_tokens": 6},
			},
		)
	})
	svc.llm, e = client.NewLLM(
		client.LLMConfig{
			BaseURL:        endpoint + "/v1",
			APIKey:         "stub",
			DefaultModel:   "good",
			AllowedModels:  []string{"good", "down", "slow", "partial", "lease"},
			MaxConcurrency: 2,
		},
	)
	eq(e == nil, e)
	bad(
		w("POST", pg, data{"targets": targets, "models": []data{{"model": "blocked"}}}),
		400,
		v1.CodeInvalidParameter,
	)
	bad(
		w("POST", golden, data{"cases": []data{{"id": "bad", "grader": "regex", "expected": "["}}}, "invalid"),
		400,
		v1.CodeInvalidParameter,
	)
	eq(calls.Load() == 0)
	matrix := rd[v1.PlaygroundRunResponse](
		t,
		w(
			"POST",
			pg,
			data{
				"targets":   targets,
				"models":    []data{{"model": "good"}, {"model": "down"}},
				"userInput": "ask",
			},
		),
		200,
	)
	cells := matrix.Cells
	eq(
		len(cells) == 4 && cells[0].TotalTokens == 6 && cells[0].RenderedMessages[1].Content == "ask" && cells[1].Error == v1.CodeLLMUnavailable && cells[2].Output != "" &&
			structured.Load() == 1,
		cells,
	)
	cases := []data{
		{"id": "exact", "grader": "exact_match", "caseInsensitive": true, "expected": `{"ok":"yes"}`},
		{"id": "part", "grader": "contains", "caseInsensitive": true, "expected": "YES"},
		{"id": "pattern", "grader": "regex", "expected": "Y.s"},
		{
			"id":             "schema",
			"grader":         "json_schema",
			"expectedSchema": data{"type": "object", "required": []string{"ok"}},
		},
		{"id": "any", "grader": "non_empty"},
	}
	req := data{"cases": cases, "baselineVersion": 1}
	bad(w("POST", golden, req), 400, v1.CodeInvalidParameter)
	run := rd[v1.EvalRunResponse](t, w("POST", golden, req, "key"), 200)
	eq(
		run.Status == "passed" && run.Summary.PassedCount == 5 && *run.Summary.BaselinePassRate == 0.2 &&
			*run.Summary.PassRateDelta == 0.8,
		run,
	)
	eq(
		rd[v1.EvalRunResponse](t, w("POST", golden, req, "key"), 200).ID == run.ID && calls.Load() == 14,
		calls.Load(),
	)
	bad(w("POST", golden, data{"cases": cases}, "key"), 409, v1.CodeIdempotentParameterMismatch)
	bad(
		w("POST", promote, data{"targetVersion": 1, "evalRunId": run.ID}, "wrong-version"),
		409,
		v1.CodeEvalGateFailed,
	)
	bad(w("POST", promote, data{"targetVersion": 2, "evalRunId": "invalid"}, "bad-id"), 409, v1.CodeEvalGateFailed)
	audit := rd[v1.ReleaseAudit](t, w("POST", promote, v2b, "gate"), 200)
	eq(audit.EvalRunID != nil && *audit.EvalRunID == run.ID)
	audits := rd[v1.ListAuditsResponse](t, w("GET", gp+"/audits", nil), 200)
	eq(*audits.Items[0].EvalRunID == run.ID)
	restored := rd[v1.ReleaseAudit](
		t,
		w("POST", rollback, data{"targetVersion": 1, "reason": "restore"}, "real-rollback"),
		200,
	)
	eq(
		restored.Status == v1.ReleaseStatusSucceeded && restored.ToVersion == 1 && restored.EvalRunID == nil,
		restored,
	)
	const uri = "artifact://tenant/projects/project/artifacts/eval-dataset/set/versions/v1"
	mu.Lock()
	as["set"] = av.ArtifactResponse{ID: "set", TenantID: "tenant", ProjectID: new("project"), Type: "eval-dataset"}
	set := av.VersionResponse{
		Payload: json.RawMessage(`{"cases":[{"id":"match","grader":"contains","expected":"Yes"}]}`),
	}
	set.ID, set.ArtifactID, set.State, set.VersionURI = "v1", "set", av.VersionReady, uri
	vs["set"] = []av.VersionResponse{set}
	mu.Unlock()
	invalidBefore := calls.Load()
	for i, grader := range []string{"contains", "regex"} {
		payload := data{
			"cases": []data{{"id": "valid", "grader": "non_empty"}, {"id": "missing", "grader": grader}},
		}
		bad(w("POST", golden, payload, "no-expected-"+grader), 400, v1.CodeInvalidParameter)
		dataset := set
		dataset.ID = "v" + strconv.Itoa(i+2)
		dataset.VersionURI = strings.TrimSuffix(uri, "v1") + dataset.ID
		dataset.Payload, _ = json.Marshal(payload)
		mu.Lock()
		vs["set"] = append(vs["set"], dataset)
		mu.Unlock()
		bad(
			w("POST", golden, data{"datasetURI": dataset.VersionURI}, "no-expected-set-"+grader),
			400,
			v1.CodeInvalidParameter,
		)
	}
	var reserved int64
	eq(
		d.Model(&table.PromptEvalRun{}).Where("asset_id = ?", gated.ID).Count(&reserved).Error == nil && reserved == 1 &&
			calls.Load() == invalidBefore,
		reserved,
		calls.Load(),
	)
	bad(
		w("POST", golden, data{"datasetURI": strings.Replace(uri, "/project/", "/other/", 1)}, "other"),
		400,
		v1.CodeInvalidParameter,
	)
	sdk, err := v1.NewClient(v1.ClientConfig{Endpoint: srv(rt.ServeHTTP), APIKey: "writer-key"})
	eq(err == nil, err)
	defer sdk.Close()
	ctx := t.Context()
	play, err := sdk.RunPlayground(
		ctx,
		v1.PlaygroundRunRequest{
			TenantID:  "tenant",
			ProjectID: "project",
			Targets:   []v1.PlaygroundTarget{{AssetID: gated.ID.String(), VersionNumber: new(int64(2))}},
		},
	)
	eq(err == nil && play.Cells[0].Output != "", err)
	datasetRun, err := sdk.RunGoldenEval(
		ctx,
		v1.GoldenEvalRequest{
			TenantID:       "tenant",
			ProjectID:      "project",
			AssetID:        gated.ID.String(),
			VersionNumber:  2,
			DatasetURI:     uri,
			IdempotencyKey: "dataset",
		},
	)
	eq(err == nil && datasetRun.Status == "passed", err, datasetRun)
	path := v1.AssetPath{AssetID: gated.ID.String()}
	listReq := v1.ListVersionEvalsRequest{
		TenantID:    "tenant",
		ProjectID:   "project",
		VersionPath: v1.VersionPath{AssetPath: path, Number: "2"},
		PageQuery:   v1.PageQuery{Limit: 1},
	}
	page, err := sdk.ListVersionEvals(ctx, listReq)
	eq(
		err == nil && len(page.Items) == 1 && page.Items[0].ID == datasetRun.ID && page.NextCursor != "" &&
			len(page.Items[0].Summary.Results) == 0,
		err,
		page,
	)
	listReq.Cursor = page.NextCursor
	page, err = sdk.ListVersionEvals(ctx, listReq)
	eq(err == nil && len(page.Items) == 1 && page.Items[0].ID == run.ID, err, page)
	detail, err := sdk.GetEvalRun(
		ctx,
		v1.GetEvalRunRequest{TenantID: "tenant", ProjectID: "project", AssetPath: path, EvalID: run.ID},
	)
	eq(err == nil && len(detail.Summary.Results) == 5, err, detail)
	bad(w("POST", golden, data{"cases": cases, "model": "down"}, "down"), 503, v1.CodeLLMUnavailable)
	failed := rd[v1.EvalRunResponse](
		t,
		w(
			"POST",
			golden,
			data{"cases": []data{{"id": "fail", "grader": "exact_match", "expected": "no"}}},
			"failed",
		),
		200,
	)
	eq(failed.Status == "failed")
	bad(
		w("POST", promote, data{"targetVersion": 2, "evalRunId": failed.ID}, "bad-status"),
		409,
		v1.CodeEvalGateFailed,
	)
	explicit := rd[v1.ReleaseAudit](
		t,
		w("POST", promote, data{"targetVersion": 2, "evalRunId": run.ID}, "explicit"),
		200,
	)
	eq(*explicit.EvalRunID == run.ID)
	invalidInput := data{"id": "no-render", "grader": "non_empty", "placeholders": data{"history": []data{}}}
	noEvidence := rd[v1.EvalRunResponse](
		t,
		w("POST", golden, data{"cases": []data{invalidInput}, "passThreshold": 0}, "no-render"),
		200,
	)
	eq(noEvidence.Status == v1.EvalStatusInsufficientEvidence && noEvidence.Summary.ErrorCount == 1, noEvidence)
	bad(
		w("POST", promote, data{"targetVersion": 2, "evalRunId": noEvidence.ID}, "no-render-release"),
		409,
		v1.CodeEvalGateFailed,
	)
	before := calls.Load()
	duplicate := data{"model": "slow", "cases": []data{{"id": "single", "grader": "non_empty"}}}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- w("POST", golden, duplicate, "concurrent") }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("missing upstream call")
	}
	replay := w("POST", golden, duplicate, "concurrent")
	close(finish)
	completed := rd[v1.EvalRunResponse](t, <-done, 200)
	pending := rd[v1.EvalRunResponse](t, replay, 200)
	eq(
		pending.ID == completed.ID && pending.Status == "running" && completed.Status == "passed" &&
			calls.Load() == before+1,
		pending,
		completed,
	)
	bad(w("GET", p+"/evals/"+run.ID, nil), 404, v1.CodeResourceNotFound)

	testEvalLeases(t, svc, d, w, golden, leaseCalls, &calls)
	testInferenceLimits(t, w, gp, pg, targets[0], src, pub, &calls)
	before = calls.Load()
	for _, emptyFirst := range []bool{false, true} {
		c := data{"id": "single", "grader": "non_empty"}
		key := "normalized-" + strconv.FormatBool(emptyFirst)
		var id string
		for _, empty := range []bool{emptyFirst, !emptyFirst} {
			if empty {
				c["placeholders"] = data{}
			} else {
				delete(c, "placeholders")
			}
			got := rd[v1.EvalRunResponse](t, w("POST", golden, data{"cases": []data{c}}, key), 200)
			eq(got.Status == "passed" && (id == "" || got.ID == id), got)
			id = got.ID
		}
	}
	eq(calls.Load() == before+2)
	before = calls.Load()
	withEmptySchema := data{"cases": []data{{"id": "s", "grader": "json_schema", "expectedSchema": data{}}}}
	omittedSchema := data{"cases": []data{{"id": "s", "grader": "json_schema"}}}
	schemaRun := rd[v1.EvalRunResponse](t, w("POST", golden, withEmptySchema, "empty-schema-fp"), 200)
	eq(schemaRun.Status == "passed" && calls.Load() == before+1, schemaRun)
	bad(w("POST", golden, omittedSchema, "empty-schema-fp"), 409, v1.CodeIdempotentParameterMismatch)
	eq(rd[v1.EvalRunResponse](t, w("POST", golden, withEmptySchema, "empty-schema-fp"), 200).ID == schemaRun.ID)
	bad(w("POST", golden, omittedSchema, "empty-schema-fp-new"), 400, v1.CodeInvalidParameter)
	eq(calls.Load() == before+1, calls.Load())
	before = calls.Load()
	partial := data{
		"model":           "partial",
		"baselineVersion": 1,
		"cases":           []data{{"id": "partial", "grader": "non_empty"}},
	}
	var partialID string
	for range 2 {
		got := rd[v1.EvalRunResponse](t, w("POST", golden, partial, "partial"), 200)
		sum := got.Summary
		eq(
			got.ID != "" && (partialID == "" || partialID == got.ID) && got.Status == "error" && sum.LLMCalls == 2 && sum.LLMSuccesses == 1 &&
				sum.Results[0].Error == v1.CodeLLMUnavailable && *sum.Results[0].BaselinePassed &&
				*sum.BaselinePassRate == 1,
			got,
		)
		partialID = got.ID
	}
	partial["model"] = "down"
	for range 2 {
		bad(w("POST", golden, partial, "total-outage"), 503, v1.CodeLLMUnavailable)
	}
	eq(calls.Load() == before+4, calls.Load())
	t.Run("AgentCanaryAndMetrics", func(t *testing.T) {
		testAgentIntegration(t, svc, sdk, w, adm, gated, chat, snippetPath, run.ID)
	})
	bad(w("PATCH", gp, data{"prodRequireEval": false}), 403, v1.CodeForbiddenManageRequired)
	eq(!rd[v1.AssetResponse](t, adm("PATCH", gp, data{"prodRequireEval": false}), 200).ProdRequireEval)
}
