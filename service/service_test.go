package service

import (
	"cmp"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/FlyTOmeLight/server-go/app"
	"github.com/FlyTOmeLight/server-go/conf"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestServer(t *testing.T) {
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dsn := cmp.Or(os.Getenv("TEST_DATABASE_URL"), os.Getenv("PROMPT_STUDIO_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	ok(err)
	defer conn.Close(context.Background())
	sc := "ps_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = conn.Exec(t.Context(), "CREATE SCHEMA "+sc)
	ok(err)
	defer conn.Exec(context.Background(), "DROP SCHEMA "+sc+" CASCADE")
	sep := map[bool]string{false: "?", true: "&"}[strings.Contains(dsn, "?")]
	free := func() string {
		l, e := net.Listen("tcp", "127.0.0.1:0")
		ok(e)
		defer l.Close()
		return l.Addr().String()
	}
	listen, admin := free(), free()
	for k, v := range map[string]string{
		"DATABASE_URL": dsn + sep + "search_path=" + sc, "LISTEN": listen, "ADMIN_LISTEN": admin,
		"TENANT_ENDPOINT": "https://tenant.example", "TENANT_SERVICE_API_KEY": strings.Repeat("t", 32),
		"ARTIFACT_ENDPOINT": "https://artifact.example", "ARTIFACT_SERVICE_API_KEY": strings.Repeat("a", 32),
	} {
		t.Setenv("PROMPT_STUDIO_"+k, v)
	}
	run, stop := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan error, 1)
	go func() {
		opts := app.Options{ConfigPath: "../conf/server/config.toml", Setup: SetupHTTP}
		done <- app.Run(run, opts, func(ctx context.Context, r *app.Runtime, cfg *Config) error {
			bad := *cfg
			bad.ForgeTenant.ServiceAPIKey = ""
			if !cfg.DB.AutoMigrate || cfg.ReleaseReconcileInterval != 5*time.Second ||
				cfg.Artifact.PutAliasTimeout != 15*time.Second || bad.Validate() == nil ||
				SetupHTTP(nil, &conf.Config{HTTPServer: conf.HTTPServerConfig{MetricsEnable: true}}) == nil {
				t.Error("invalid defaults or validation")
			}
			return Build(ctx, r, cfg)
		})
	}()
	defer func() { stop(); ok(<-done) }()
	hc := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	get := func(addr, path string) int {
		resp, err := hc.Get("http://" + addr + path)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		ok(err)
		if path == "/readyz" && resp.StatusCode == 200 && !strings.Contains(string(b), `"postgres":"ok"`) {
			t.Errorf("readyz: %s", b)
		}
		return resp.StatusCode
	}
	for get(listen, "/readyz") != 200 {
		ok(run.Err())
		time.Sleep(10 * time.Millisecond)
	}
	if get(admin, "/metrics") != 200 || get(listen, "/metrics") != 404 || get(listen, "/v1/prompts") != 400 {
		t.Fatal("unexpected routes")
	}
}
