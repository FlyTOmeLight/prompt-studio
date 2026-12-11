package promptspec

import (
	"reflect"
	"strings"
	"testing"
)

func TestArtifactURIParsing(t *testing.T) {
	t.Run("fixed", func(t *testing.T) {
		u, err := ParseArtifactURI("artifact://tenant/projects/project%20one/artifacts/prompt/p/versions/12")
		want := ArtifactURI{
			TenantID:     "tenant",
			ProjectID:    "project one",
			ArtifactType: "prompt",
			ArtifactID:   "p",
			VersionID:    "12",
		}
		if err != nil || !reflect.DeepEqual(u, want) {
			t.Fatalf("got %+v, %v; want %+v", u, err, want)
		}
	})
	t.Run("tenant_alias", func(t *testing.T) {
		u, err := ParseArtifactURI("artifact://tenant/artifacts/prompt/p/aliases/latest")
		if err != nil || u.ProjectID != "" || u.Alias != "latest" || u.VersionID != "" {
			t.Fatalf("got %+v, %v", u, err)
		}
	})
	for _, raw := range []string{
		"http://tenant/artifacts/prompt/p/versions/12",
		"artifact://tenant/artifacts/prompt/p",
		"artifact://tenant/artifacts/prompt/p/files/x",
		"artifact://tenant/artifacts/Prompt/p/versions/12",
		"artifact://tenant/artifacts/prompt/p/versions/12/extra",
		"artifact://tenant/artifacts/prompt/p/versions/",
		"artifact://tenant/artifacts/prompt/p/versions/12?",
		"artifact://tenant/artifacts/prompt/p/versions/12#",
		"artifact://user@tenant/artifacts/prompt/p/versions/12",
		"artifact://tenant:123/artifacts/prompt/p/versions/12",
		"artifact://tenant/projects//artifacts/prompt/p/versions/12",
		"artifact://tenant/projects/../artifacts/prompt/p/versions/12",
		"artifact://tenant/projects/project%2Fone/artifacts/prompt/p/versions/12",
		"artifact://tenant/artifacts/prompt/%2e%2e/versions/12",
		"artifact://tenant/artifacts/prompt/p/versions/%00",
		"artifact://tenant/artifacts/prompt/p/versions/%ff",
		"artifact://tenant/artifacts/prompt/p/versions/%bad-escape%",
		"artifact://tenant/artifacts/prompt/p/versions/" + strings.Repeat("x", 37),
	} {
		_, err := ParseArtifactURI(raw)
		if err == nil {
			t.Errorf("parsed malformed URI %q", raw)
		} else {
			wantCode(t, err, InvalidParameter)
		}
	}
}

func TestScopedURIValidation(t *testing.T) {
	for _, prefix := range []string{
		"artifact://tenant/projects/project/artifacts/prompt/p/",
		"artifact://tenant/artifacts/prompt/p/",
	} {
		for _, tt := range []struct {
			suffix string
			ok     bool
		}{
			{suffix: "versions/12", ok: true},
			{suffix: "aliases/staging", ok: true},
			{suffix: "aliases/preview", ok: true},
			{suffix: "aliases/production", ok: true},
			{suffix: "aliases/latest", ok: false},
			{suffix: "aliases/canary", ok: false},
		} {
			err := ValidateAgentPromptURI(prefix + tt.suffix)
			if tt.ok && err != nil {
				t.Errorf("%s%s: %v", prefix, tt.suffix, err)
			} else if !tt.ok {
				wantCode(t, err, InvalidParameter)
			}
		}
	}
	wantCode(t, ValidateAgentPromptURI(snippetURI), InvalidParameter)

	const prefix = "artifact://tenant/projects/project/artifacts/prompt/p/"
	for _, tt := range []struct {
		name, uri, tenant, project string
		shared, ok                 bool
	}{
		{name: "same_project", uri: snippetURI, tenant: "tenant", project: "project", shared: false, ok: true},
		{name: "wrong_project", uri: snippetURI, tenant: "tenant", project: "wrong", shared: true, ok: false},
		{name: "wrong_tenant", uri: snippetURI, tenant: "wrong", project: "project", shared: true, ok: false},
		{name: "tenant_shared_disabled", uri: "artifact://tenant/artifacts/prompt-snippet/s/versions/v", tenant: "tenant", project: "project", shared: false, ok: false},
		{name: "tenant_shared_enabled", uri: "artifact://tenant/artifacts/prompt-snippet/s/versions/v", tenant: "tenant", project: "project", shared: true, ok: true},
		{name: "tenant_prompt_uses_tenant_snippet", uri: "artifact://tenant/artifacts/prompt-snippet/s/versions/v", tenant: "tenant", project: "", shared: true, ok: true},
		{name: "tenant_prompt_rejects_project_snippet", uri: snippetURI, tenant: "tenant", project: "", shared: true, ok: false},
		{name: "alias", uri: "artifact://tenant/projects/project/artifacts/prompt-snippet/s/aliases/production", tenant: "tenant", project: "project", shared: false, ok: false},
		{name: "wrong_type", uri: prefix + "versions/v", tenant: "tenant", project: "project", shared: false, ok: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateSnippetRefURI(tt.uri, tt.tenant, tt.project, tt.shared)
			if tt.ok && err != nil {
				t.Fatal(err)
			} else if !tt.ok {
				wantCode(t, err, SnippetReferenceInvalid)
			}
		})
	}
}
