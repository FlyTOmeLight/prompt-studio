package table_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FlyTOmeLight/server-go/db"
	_ "github.com/FlyTOmeLight/server-go/db/postgres"
	"github.com/google/uuid"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	gormschema "gorm.io/gorm/schema"

	"github.com/FlyTOmeLight/prompt-studio/internal/schema"
	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func TestPromptModels(t *testing.T) {
	for _, tc := range []struct {
		model   any
		name    string
		columns map[string]string
	}{
		{model: &table.PromptAsset{}, name: "prompt_assets", columns: map[string]string{"id": "uuid", "labels_json": "jsonb", "archived_at": "timestamptz", "created_at": "timestamptz", "updated_at": "timestamptz"}},
		{model: &table.PromptDependency{}, name: "prompt_dependencies", columns: map[string]string{"prompt_asset_id": "uuid", "snippet_asset_id": "uuid", "created_at": "timestamptz"}},
		{model: &table.PromptEvalRun{}, name: "prompt_eval_runs", columns: map[string]string{"summary_json": "jsonb", "created_at": "timestamptz", "finished_at": "timestamptz"}},
		{model: &table.PromptReleaseAudit{}, name: "prompt_release_audits", columns: map[string]string{"lease_until": "timestamptz", "created_at": "timestamptz", "resolved_at": "timestamptz", "request_key": "varchar(64)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := gormschema.Parse(tc.model, &sync.Map{}, gormschema.NamingStrategy{})
			if err != nil {
				t.Fatal(err)
			}
			if s.Table != tc.name {
				t.Fatalf("table = %q, want %q", s.Table, tc.name)
			}
			for column, dataType := range tc.columns {
				field := s.FieldsByDBName[column]
				if field == nil || string(field.DataType) != dataType {
					t.Errorf("column %s should have data type %s", column, dataType)
				}
			}
		})
	}
}

func TestPromptTablesPostgres(t *testing.T) {
	dsn := os.Getenv("PROMPT_STUDIO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PROMPT_STUDIO_TEST_DATABASE_URL to run PostgreSQL constraint checks")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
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
	schemaName := "prompt_studio_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := database.Exec("CREATE SCHEMA " + schemaName).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Exec("DROP SCHEMA " + schemaName + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})
	schemaURL, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	params := schemaURL.Query()
	params.Set("search_path", schemaName)
	schemaURL.RawQuery = params.Encode()
	scoped, err := db.NewDB(ctx, &db.Config{Driver: db.DriverPostgreSQL, DSN: schemaURL.String()})
	if err != nil {
		t.Fatal(err)
	}
	scoped.Logger = gormlogger.Default.LogMode(gormlogger.Silent)
	scopedPool, err := scoped.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scopedPool.Close() })

	// Concurrent initializers must both succeed on an empty schema.
	initializers := make(chan error, 2)
	for range 2 {
		go func() { initializers <- schema.Init(ctx, scoped) }()
	}
	for range 2 {
		if err := <-initializers; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	project := "project"
	shared := table.PromptAsset{
		TenantID:   "tenant",
		Kind:       promptv1.AssetKindSnippet,
		Name:       "Example",
		ArtifactID: "shared",
	}
	projectAsset := table.PromptAsset{
		TenantID:   "tenant",
		ProjectID:  &project,
		Kind:       promptv1.AssetKindSnippet,
		Name:       "example",
		ArtifactID: "project",
	}
	for _, asset := range []*table.PromptAsset{&shared, &projectAsset} {
		if err := scoped.Create(asset).Error; err != nil {
			t.Fatal(err)
		}
		got, err := table.GetPromptAsset(ctx, scoped, "tenant", asset.ProjectID, asset.ID)
		if err != nil || got == nil || got.ArtifactID != asset.ArtifactID || got.LabelsJSON == nil {
			t.Fatalf("scope lookup = %+v, error = %v", got, err)
		}
		duplicate := table.PromptAsset{
			TenantID: asset.TenantID, ProjectID: asset.ProjectID, Kind: promptv1.AssetKindSnippet,
			Name: "EXAMPLE", ArtifactID: "duplicate",
		}
		checkUniqueViolation(t, scoped.Create(&duplicate).Error)
	}
	if got, err := table.GetPromptAsset(
		ctx,
		scoped,
		"tenant",
		&project,
		shared.ID,
	); got != nil ||
		!errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("cross-scope lookup = %+v, error = %v", got, err)
	}

	dep := table.PromptDependency{
		TenantID: "tenant", PromptAssetID: projectAsset.ID, PromptVersion: 1,
		SnippetAssetID: shared.ID, SnippetAlias: "example", SnippetVersionURI: "version-uri",
	}
	if err := scoped.Create(&dep).Error; err != nil {
		t.Fatal(err)
	}
	checkUniqueViolation(t, scoped.Create(&dep).Error)
	var deps []table.PromptDependency
	if err := table.DependenciesBySnippet(scoped.WithContext(ctx), "tenant", shared.ID).
		Find(&deps).
		Error; err != nil ||
		len(deps) != 1 ||
		deps[0].PromptAssetID != projectAsset.ID {
		t.Fatalf("reverse lookup = %+v, error = %v", deps, err)
	}

	audit := table.PromptReleaseAudit{
		TenantID:           "tenant",
		ProjectID:          project,
		AssetID:            projectAsset.ID,
		Alias:              promptv1.AliasProduction,
		Action:             promptv1.ReleaseActionPromote,
		Status:             promptv1.ReleaseStatusPending,
		ToVersion:          1,
		ActorID:            "actor",
		RequestKey:         "first",
		RequestFingerprint: "fingerprint",
	}
	if err := scoped.Create(&audit).Error; err != nil {
		t.Fatal(err)
	}
	competing := audit
	competing.ID, competing.RequestKey, competing.Status = uuid.Nil, "second", promptv1.ReleaseStatusUnknown
	checkUniqueViolation(t, scoped.Create(&competing).Error)
	competing.Status = promptv1.ReleaseStatusSucceeded
	if err := scoped.Create(&competing).Error; err != nil {
		t.Fatal(err)
	}
	competing.ID, competing.Alias = uuid.Nil, promptv1.AliasStaging
	checkUniqueViolation(t, scoped.Create(&competing).Error)
	got, err := table.GetPromptReleaseAuditByRequestKey(ctx, scoped, "tenant", project, "first")
	if err != nil || got == nil || got.ID != audit.ID {
		t.Fatalf("request key lookup = %+v, error = %v", got, err)
	}
}

func checkUniqueViolation(t *testing.T, err error) {
	t.Helper()
	var state interface{ SQLState() string }
	if !errors.As(err, &state) || state.SQLState() != "23505" {
		t.Fatalf("error = %v, want PostgreSQL unique violation", err)
	}
}
