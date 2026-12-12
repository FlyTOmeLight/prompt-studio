package prompt

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FlyTOmeLight/server-go/constants"

	"github.com/FlyTOmeLight/prompt-studio/internal/client"
	v1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func testAgentIntegration(
	t *testing.T,
	svc *Service,
	sdk *v1.Client,
	w, admin reqFn,
	asset v1.AssetResponse,
	chat, snippet, evalID string,
) {
	path := "/v1/prompts/" + asset.ID.String()
	route := path + "/agent-rollout"
	start := v1.AgentRolloutRequest{
		TenantID:       "tenant",
		ProjectID:      "project",
		AssetID:        asset.ID.String(),
		IdempotencyKey: "start",
		AgentID:        "a",
		Action:         v1.ReleaseActionAgentCanaryStart,
		TargetVersion:  2,
		CanaryWeight:   10,
	}
	bad := func(rec *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		got := rd[data](t, rec, status)
		if strings.Contains(rec.Body.String(), "private-") {
			t.Fatal("prompt defaults leaked in error response")
		}
		if got["code"] != code || strings.Contains(rec.Body.String(), "sensitive") {
			t.Fatalf("want %s, got %s", code, rec.Body)
		}
	}
	bad(w("POST", route, start, "off"), 503, v1.CodeAgenticKitUnavailable)
	bad(w("GET", path+"/metrics", nil), 503, v1.CodeAgenticKitUnavailable)
	bad(w("GET", snippet+"/metrics", nil), 400, v1.CodeInvalidParameter)
	bad(w("POST", route, start), 400, v1.CodeInvalidParameter)
	for _, p := range []string{chat, snippet} {
		bad(w("POST", p+"/agent-rollout", start, "wrong"), 400, v1.CodeInvalidParameter)
	}
	const since = "2026-05-01T00:00:00Z"
	const until = "2026-05-02T00:00:00Z"
	const offsetSince = "2026-05-01T00:00:00.123456789+08:00"
	const offsetUntil = "2026-05-02T00:00:00.1-05:30"
	group := v1.PromptMetricGroup{
		ArtifactID:     asset.ArtifactID,
		PromptVersion:  "2",
		AgentID:        "a",
		AgentVersion:   "7",
		RoutingBucket:  "canary",
		RunCount:       10,
		CompletedCount: 8,
		FailedCount:    1,
		CanceledCount:  1,
		SuccessRate:    .8,
		P50DurationMs:  7.2,
		P95DurationMs:  11,
		TotalTokens:    101,
		TotalCostUSD:   .09,
	}
	source := data{
		"body": data{"template": "{{locale}} {{question}}"},
		"variablesSchema": data{
			"type": "object", "additionalProperties": false,
			"properties": data{
				"locale":   data{"type": "string", "enum": []string{"private-en", "private-fr"}},
				"question": data{"type": "string"},
			},
			"required": []string{"locale", "question"},
		},
	}
	target := rd[v1.PublishVersionResponse](
		t,
		w("POST", path+"/versions", data{"promptSource": source}, "defaults-target"),
		201,
	).Version
	var writes atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, r *http.Request) {
		h := r.Header.Get
		if h(constants.HeaderRequestID) == "" {
			t.Error("missing Request-ID")
		}
		if r.Method == "GET" && r.URL.Path == "/internal/v1/metrics/prompts" {
			q := r.URL.Query()
			validRange := q.Get("since") == since && q.Get("until") == until ||
				q.Get("since") == offsetSince && q.Get("until") == offsetUntil
			if h("Authorization") != "Bearer service" || h(constants.HeaderImpersonateUserID) != "writer" ||
				h(constants.HeaderImpersonateTenantID) != "tenant" ||
				h(constants.HeaderImpersonateProjectID) != "project" ||
				h(constants.HeaderProjectID) != "" ||
				q.Get("artifactID") != asset.ArtifactID ||
				len(q) != 4 || !validRange {
				t.Error("incorrect propagation or metrics query")
			}
			switch q.Get("agentID") {
			case "invalid-service-key":
				http.Error(res, "sensitive", 401)
				return
			case "down":
				http.Error(res, "sensitive", 503)
				return
			case "a":
			default:
				t.Error("missing agent filter")
			}
			_ = json.NewEncoder(res).Encode(data{"items": []v1.PromptMetricGroup{group}})
			return
		}
		id, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/agents/"), "/")
		if h(constants.HeaderTenantID) != "tenant" || h(constants.HeaderProjectID) != "project" ||
			h(constants.HeaderImpersonateUserID) != "" {
			t.Error("incorrect rollout scope")
		}
		actor := "writer"
		if id == "forced" {
			actor = "admin"
		}
		if h("Authorization") != "Bearer "+actor+"-key" {
			t.Error("missing original user token")
		}
		if r.Method != "PUT" || r.URL.Path != "/v1/agents/"+id+"/rollout" {
			t.Error("unexpected Agent pre-read or incorrect rollout path")
			res.WriteHeader(http.StatusNotFound)
			return
		}
		writes.Add(1)
		in := dec[client.RolloutUpdate](r)
		if status, err := strconv.Atoi(id); err == nil {
			http.Error(res, "sensitive", status)
			return
		}
		var migrated int64
		candidate := new(int64(7))
		switch {
		case in.CreateCanaryFromPublished:
			if in.CanaryWeight != 10 {
				t.Error("start weight")
			}
			override := in.PromptOverride
			wantURI := asset.ArtifactURI + "/versions/v2"
			if id == "forced" || id == "sub-explicit" {
				sub := in.SubAgentPromptOverrides["reviewer"]
				if override != nil || len(in.SubAgentPromptOverrides) != 1 {
					t.Error("expected only a sub-agent override")
				}
				override = &sub
				wantURI = asset.ArtifactURI + "/versions/v1"
			}
			if id == "explicit" || id == "sub-explicit" || id == "clear" {
				wantURI = target.VersionURI
			}
			if override == nil || override.ArtifactURI != wantURI {
				t.Error("incorrect pinned prompt")
				return
			}
			switch id {
			case "clear":
				if override.Defaults == nil || len(*override.Defaults) != 0 {
					t.Error("missing explicit empty defaults")
				}
			case "explicit", "sub-explicit":
				if override.Defaults == nil || len(*override.Defaults) != 1 ||
					(*override.Defaults)["locale"] != "private-en" {
					t.Error("expected caller defaults only")
				}
			default:
				if override.Defaults != nil {
					t.Error("expected upstream inheritance")
				}
			}
		case in.ForceMigrateActiveSessions:
			if in.CanaryWeight != 0 || in.PromoteCanary {
				t.Error("rollback input")
			}
			if id == "timeout" {
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					t.Error("rollout did not time out")
				}
				return
			}
			migrated = 3
		case in.PromoteCanary:
			candidate = nil
		default:
			if in.CanaryWeight != 50 || in.ExpectedRolloutRevision != 1 || in.PromptOverride != nil {
				t.Error("incorrect adjustment")
			}
		}
		_ = json.NewEncoder(res).
			Encode(client.RolloutResult{Agent: v1.AgentRolloutState{ID: id, RolloutRevision: in.ExpectedRolloutRevision + 1, CanaryWeight: in.CanaryWeight, CanaryVersion: candidate}, MigratedSessions: migrated})
	}))
	defer peer.Close()
	var err error
	svc.agentic, err = client.NewAgentic(
		client.AgenticConfig{Endpoint: peer.URL, ServiceAPIKey: "service", Timeout: time.Second},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { svc.agentic = nil }()
	first, err := sdk.AgentRollout(t.Context(), start)
	if err != nil || first.Agent.RolloutRevision != 1 || first.Audit.Alias != "agent:a" ||
		*first.Audit.CanaryWeight != 10 ||
		*first.Audit.TargetAgentID != "a" ||
		first.Audit.Status != "succeeded" || first.MigratedSessions == nil || *first.MigratedSessions != 0 {
		t.Fatal(first, err)
	}
	replay, err := sdk.AgentRollout(t.Context(), start)
	if err != nil || replay.Audit.ID != first.Audit.ID || replay.Agent.RolloutRevision != 1 ||
		replay.MigratedSessions == nil ||
		*replay.MigratedSessions != 0 ||
		writes.Load() != 1 {
		t.Fatal("start replay", err)
	}
	custom := start
	custom.TargetVersion = target.Number
	for _, defaults := range []data{{"unknown": "private-en"}, {"locale": 42}, {"locale": "private-invalid"}} {
		custom.PromptDefaults = &defaults
		bad(w("POST", route, custom, "invalid-defaults"), 400, v1.CodeInvalidParameter)
	}
	custom.PromptDefaults = &data{}
	custom.Action = v1.ReleaseActionAgentCanaryAdjust
	bad(w("POST", route, custom, "invalid-adjust"), 400, v1.CodeInvalidParameter)
	if writes.Load() != 1 {
		t.Fatal("invalid defaults reached Agentic Kit")
	}
	changed := start
	changed.CanaryWeight = 50
	bad(w("POST", route, changed, "start"), 409, v1.CodeIdempotentParameterMismatch)
	changed.ForceMigrateActiveSessions = true
	bad(w("POST", route, changed, "invalid"), 400, v1.CodeInvalidParameter)
	adj := data{"agentID": "a", "action": "agent_canary_adjust", "canaryWeight": 50, "expectedRolloutRevision": 1}
	out := rd[v1.AgentRolloutResponse](t, w("POST", route, adj, "adjust"), 200)
	if out.Agent.RolloutRevision != 2 || out.Audit.ToVersion != 2 {
		t.Fatal(out)
	}
	promote := data{
		"agentID":                 "a",
		"action":                  "agent_canary_promote",
		"expectedRolloutRevision": 2,
		"targetVersion":           1,
	}
	bad(w("POST", route, promote, "wrong-version"), 409, v1.CodeRevisionConflict)
	delete(promote, "targetVersion")
	promote["evalRunId"] = "invalid"
	bad(w("POST", route, promote, "missing"), 409, v1.CodeEvalGateFailed)
	promote["evalRunId"] = evalID
	out = rd[v1.AgentRolloutResponse](t, w("POST", route, promote, "promote"), 200)
	if *out.Audit.EvalRunID != evalID || out.Agent.CanaryVersion != nil || out.Audit.ActorID != "writer" {
		t.Fatal(out)
	}
	start.ExpectedRolloutRevision = 3
	rd[v1.AgentRolloutResponse](t, w("POST", route, start, "again"), 200)
	rollback := data{
		"agentID":                    "a",
		"action":                     "agent_canary_rollback",
		"expectedRolloutRevision":    4,
		"forceMigrateActiveSessions": true,
	}
	bad(w("POST", route, rollback, "missing-reason"), 400, v1.CodeInvalidParameter)
	rollback["reason"] = "regression"
	for range 2 {
		out = rd[v1.AgentRolloutResponse](t, w("POST", route, rollback, "rollback"), 200)
		if out.MigratedSessions == nil || *out.MigratedSessions != 3 || !out.Audit.ForceMigrateActiveSessions ||
			*out.Audit.CanaryWeight != 0 ||
			writes.Load() != 5 {
			t.Fatal(out)
		}
	}
	start.AgentID, start.ExpectedRolloutRevision, start.SubAgentName, start.TargetVersion = "forced", 0, "reviewer", 1
	rd[v1.AgentRolloutResponse](t, admin("POST", route, start, "sub"), 200)
	force := data{"agentID": "forced", "action": "agent_canary_promote", "expectedRolloutRevision": 1}
	bad(admin("POST", route, force, "gate"), 409, v1.CodeEvalGateFailed)
	force["force"] = true
	bad(admin("POST", route, force, "reason"), 400, v1.CodeInvalidParameter)
	force["reason"] = "urgent"
	bad(w("POST", route, force, "force"), 403, v1.CodeForbiddenManageRequired)
	out = rd[v1.AgentRolloutResponse](t, admin("POST", route, force, "force"), 200)
	if !out.Audit.Force || out.Audit.Reason != "urgent" || out.Audit.EvalRunID != nil ||
		out.Audit.SubAgentName != "reviewer" {
		t.Fatal(out)
	}
	custom.Action = v1.ReleaseActionAgentCanaryStart
	custom.AgentID, custom.IdempotencyKey = "clear", "clear"
	if _, err := sdk.AgentRollout(t.Context(), custom); err != nil {
		t.Fatal(err)
	}
	custom.PromptDefaults = nil
	bad(w("POST", route, custom, "clear"), 409, v1.CodeIdempotentParameterMismatch)
	// The question is supplied only at runtime. Validate the supplied locale alone.
	custom.PromptDefaults = &data{"locale": "private-en"}
	custom.AgentID, custom.IdempotencyKey = "explicit", "explicit"
	if _, err := sdk.AgentRollout(t.Context(), custom); err != nil {
		t.Fatal(err)
	}
	custom.PromptDefaults = &data{"locale": "private-fr"}
	bad(w("POST", route, custom, "explicit"), 409, v1.CodeIdempotentParameterMismatch)
	custom.PromptDefaults = &data{"locale": "private-en"}
	custom.AgentID, custom.SubAgentName = "sub-explicit", "reviewer"
	rd[v1.AgentRolloutResponse](t, w("POST", route, custom, "sub-explicit"), 200)
	var rows []string
	if err := svc.db.WithContext(t.Context()).Raw(
		"SELECT to_jsonb(a)::text FROM prompt_release_audits a WHERE asset_id = ? AND action = 'agent_canary_start'", asset.ID,
	).
		Scan(&rows).Error; err != nil || len(rows) != 6 {
		t.Fatal("expected only six admitted starts", len(rows), err)
	}
	for _, row := range rows {
		if strings.Contains(strings.ToLower(row), "defaults") || strings.Contains(row, "locale") ||
			strings.Contains(row, "private-") {
			t.Fatal("prompt defaults leaked into release audit")
		}
	}
	start.AgentID, start.SubAgentName, start.TargetVersion = "timeout", "", 2
	rd[v1.AgentRolloutResponse](t, w("POST", route, start, "before-timeout"), 200)
	rollback["agentID"], rollback["expectedRolloutRevision"] = "timeout", 1
	beforeTimeout := writes.Load()
	for range 2 {
		bad(w("POST", route, rollback, "timeout"), 503, v1.CodeReleaseOutcomeUnknown)
	}
	if writes.Load() != beforeTimeout+1 {
		t.Fatal("timed-out mutation was repeated")
	}
	// Simulate a crash after lease acquisition. No service credential can
	// determine whether the owner-only rollout reached the upstream.
	if err := svc.db.WithContext(t.Context()).Exec(`INSERT INTO prompt_release_audits
       (tenant_id,project_id,asset_id,alias,action,status,lease_until,to_version,
        target_agent_id,actor_id,request_key,request_fingerprint,created_at)
       VALUES ('tenant','project',?,'agent:expired','agent_canary_start','pending',
        now()-interval '1 second',1,'expired','writer','interrupted','digest',now())`, asset.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.ReconcileExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	start.AgentID = "expired"
	bad(w("POST", route, start, "retry-expired"), 503, v1.CodeReleaseOutcomeUnknown)
	statuses := map[int]string{
		400: v1.CodeInvalidParameter, 401: v1.CodeAccessDenied, 403: v1.CodeAccessDenied,
		404: v1.CodeResourceNotFound, 409: v1.CodeRevisionConflict, 503: v1.CodeReleaseOutcomeUnknown,
	}
	for status, code := range statuses {
		start.AgentID = strconv.Itoa(status)
		before := writes.Load()
		for range 2 {
			bad(w("POST", route, start, start.AgentID), status, code)
		}
		if writes.Load() != before+1 {
			t.Fatal("replayed mutation")
		}
	}
	audits := rd[v1.ListAuditsResponse](t, w("GET", path+"/audits?limit=100", nil), 200)
	var failed, unknown int
	for _, a := range audits.Items {
		if a.TargetAgentID == nil {
			continue
		}
		if a.Status == "failed" {
			failed++
		}
		if a.Status == "unknown" && a.LeaseUntil != nil {
			unknown++
			if *a.TargetAgentID == "expired" {
				continue
			}
			if *a.TargetAgentID == "timeout" {
				resolve := path + "/audits/" + a.ID.String() + "/resolve"
				resolution := data{"resolvedStatus": "succeeded", "reason": "verified rollback"}
				rd[v1.ReleaseAudit](t, admin("POST", resolve, resolution, "timeout-resolved"), 200)
				before := writes.Load()
				rec := w("POST", route, rollback, "timeout")
				replayed := rd[v1.AgentRolloutResponse](t, rec, 200)
				if replayed.MigratedSessions != nil ||
					strings.Contains(rec.Body.String(), "migratedSessions") ||
					!replayed.Audit.ForceMigrateActiveSessions ||
					writes.Load() != before {
					t.Fatal("manually resolved rollback invented a migration count or wrote again")
				}
				continue
			}
			if *a.TargetAgentID != "503" {
				t.Fatal("unknown on wrong agent")
			}
			start.AgentID = "503"
			bad(w("POST", route, start, "blocked"), 503, v1.CodeReleaseOutcomeUnknown)
			resolve := path + "/audits/" + a.ID.String() + "/resolve"
			resolution := data{
				"resolvedStatus":  "succeeded",
				"reason":          "verified revision",
				"toAliasRevision": 99,
			}
			bad(admin("POST", resolve, resolution, "wrong-cas"), 400, v1.CodeInvalidParameter)
			delete(resolution, "toAliasRevision")
			confirmed := rd[v1.ReleaseAudit](t, admin("POST", resolve, resolution, "confirmed"), 200)
			if confirmed.LeaseUntil != nil || *confirmed.ToAliasRevision != 1 {
				t.Fatal(confirmed)
			}
			before := writes.Load()
			replay := rd[v1.AgentRolloutResponse](t, w("POST", route, start, "503"), 200)
			if replay.Agent != nil || replay.MigratedSessions != nil ||
				replay.Audit.Status != "succeeded" ||
				writes.Load() != before {
				t.Fatal("manual resolution replay", replay)
			}
		}
	}
	if failed != 5 || unknown != 3 {
		t.Fatal("unexpected failures", failed, unknown)
	}
	metrics := v1.GetPromptMetricsRequest{
		TenantID:  "tenant",
		ProjectID: "project",
		AssetID:   asset.ID.String(),
		AgentID:   "a",
		Since:     since,
		Until:     until,
	}
	m, err := sdk.GetPromptMetrics(t.Context(), metrics)
	if err != nil || len(m.Items) != 1 || m.Items[0] != group || m.AssetID != metrics.AssetID ||
		m.ArtifactID != asset.ArtifactID ||
		m.Since != since ||
		m.Until != until {
		t.Fatal(m, err)
	}
	metrics.Since, metrics.Until = offsetSince, offsetUntil
	if m, err := sdk.GetPromptMetrics(
		t.Context(),
		metrics,
	); err != nil || m.Since != offsetSince ||
		m.Until != offsetUntil {
		t.Fatal("valid fractional timestamp with offset rejected", err)
	}
	metrics.Since, metrics.Until = "2026-05-01T00:00:00z", until
	if _, err := sdk.GetPromptMetrics(t.Context(), metrics); err != nil {
		t.Fatal("lowercase UTC designator rejected", err)
	}
	prefix := path + "/metrics?tenantID=evil&projectID=evil&artifactID=evil&since=" + since + "&until=" + until + "&agentID="
	rd[v1.PromptMetricsResponse](t, w("GET", prefix+"a", nil), 200)
	bad(w("GET", prefix+"down", nil), 503, v1.CodeAgenticKitUnavailable)
	bad(w("GET", prefix+"invalid-service-key", nil), 503, v1.CodeAgenticKitUnavailable)
	for _, offset := range []string{"%2B24:00", "%2B00:60", "-24:00", "-00:60"} {
		bad(
			w("GET", path+"/metrics?since=2026-05-01T00:00:00"+offset+"&until="+until, nil),
			400,
			v1.CodeInvalidParameter,
		)
		bad(w("GET", path+"/metrics?until=2026-05-02T00:00:00"+offset, nil), 400, v1.CodeInvalidParameter)
	}
	bad(w("GET", path+"/metrics?since=yesterday", nil), 400, v1.CodeInvalidParameter)
	bad(w("GET", path+"/metrics?since="+until+"&until="+since, nil), 400, v1.CodeInvalidParameter)
}
