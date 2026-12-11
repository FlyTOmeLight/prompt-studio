package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/server-go/constants"
	"github.com/FlyTOmeLight/server-go/db"
	core "github.com/FlyTOmeLight/server-go/pkg"
	"github.com/google/uuid"
)

func TestNewComposableService(t *testing.T) {
	dsn := os.Getenv("PROMPT_STUDIO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PROMPT_STUDIO_TEST_DATABASE_URL for the PostgreSQL service integration test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	open := func(dsn string) *db.DB {
		t.Helper()
		database, err := db.NewDB(ctx, &db.Config{Driver: db.DriverPostgreSQL, DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		pool, err := database.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pool.Close() })
		return database
	}

	admin := open(dsn)
	name := "ps_service_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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

	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(constants.HeaderContentType, "application/json")
		switch r.URL.Path {
		case "/internal/v1/scope/resolve":
			projectID := "project"
			_ = json.NewEncoder(w).Encode(tenantv1.ResolveScopeResponse{
				TenantID: "tenant", ProjectID: &projectID, UserID: "actor",
				Principal: &tenantv1.Principal{ID: "actor"}, OwnershipState: "active",
			})
		case "/internal/v1/access/check":
			_ = json.NewEncoder(w).Encode(tenantv1.CheckAccessResponse{
				Allowed: true, TenantID: "tenant", ProjectID: "project",
			})
		default:
			t.Errorf("unexpected peer request to %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(peer.Close)
	tenant, err := tenantv1.New(tenantv1.Config{Endpoint: peer.URL, ServiceAPIKey: strings.Repeat("t", 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tenant.Close() })
	artifact, err := NewArtifact(ArtifactConfig{Endpoint: peer.URL, ServiceAPIKey: strings.Repeat("a", 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = artifact.Close() })

	service, err := New(ctx, database, Options{AutoMigrate: true, Tenant: tenant, Artifact: artifact})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		if err := service.Stop(stopCtx); err != nil {
			t.Error(err)
		}
	})
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}

	core.SetMode(core.TestMode)
	router := core.NewEngine()
	if err := service.RegisterRoutes(router.Group("/")); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/prompts", nil)
	req.Header.Set(constants.HeaderAuthorization, "Bearer user-key")
	req.Header.Set(constants.HeaderTenantID, "tenant")
	req.Header.Set(constants.HeaderProjectID, "project")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"items":[]}` {
		t.Fatalf("list through composed service: %d %s", rec.Code, rec.Body.String())
	}

	if err := service.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.Start(ctx); err == nil {
		t.Fatal("stopped service accepted a new start")
	}
}
