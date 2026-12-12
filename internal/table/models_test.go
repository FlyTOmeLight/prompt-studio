package table_test

import (
	"cmp"
	"errors"
	"os"
	"testing"

	"github.com/FlyTOmeLight/server-go/db"
	_ "github.com/FlyTOmeLight/server-go/db/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/schema"
)

func TestPromptTablesPostgres(t *testing.T) {
	dsn := cmp.Or(os.Getenv("TEST_DATABASE_URL"), os.Getenv("PROMPT_STUDIO_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	m := db.Module{Config: &db.Config{Driver: db.DriverPostgreSQL, DSN: dsn}}
	ok(m.Initialize(t.Context()))
	defer m.Close(t.Context())
	tx := m.DB.Begin()
	defer tx.Rollback()
	ns := `"ps_` + uuid.NewString() + `"`
	ok(tx.Exec("CREATE SCHEMA " + ns).Error)
	ok(tx.Exec("SET LOCAL search_path TO " + ns).Error)
	ok(schema.Init(t.Context(), tx))
	dup := func(idx, q string, args ...any) {
		t.Helper()
		err := tx.Transaction(func(r *gorm.DB) error { return r.Exec(q, args...).Error })
		e, isPg := errors.AsType[*pgconn.PgError](err)
		if !isPg || e.Code != "23505" || e.ConstraintName != idx {
			t.Fatalf("want %s, got %v", idx, err)
		}
	}
	const asset = `INSERT INTO prompt_assets (tenant_id, project_id, kind, name, artifact_id, created_at, updated_at) VALUES ('t', ?, 'prompt', ?, gen_random_uuid()::text, now(), now())`
	for idx, proj := range map[string]any{"uk_prompt_assets_tenant_name": nil, "uk_prompt_assets_project_name": "p"} {
		ok(tx.Exec(asset, proj, "Example").Error)
		dup(idx, asset, proj, "EXAMPLE")
	}
	const audit = `INSERT INTO prompt_release_audits (tenant_id, project_id, asset_id, alias, action, status, to_version, actor_id, request_key, request_fingerprint, created_at) VALUES ('t','p',?,'production','promote',?,1,'actor',?,'digest',now())`
	id := uuid.New()
	ok(tx.Exec(audit, id, "pending", "a").Error)
	dup("uk_prompt_release_audits_inflight", audit, id, "unknown", "b")
	ok(tx.Exec(audit, id, "succeeded", "b").Error)
}
