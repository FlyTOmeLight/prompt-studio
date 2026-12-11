package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/FlyTOmeLight/server-go/conf"
)

func TestServerConfig(t *testing.T) {
	t.Setenv("PROMPT_STUDIO_DATABASE_URL", "postgres://localhost/promptstudio")
	t.Setenv("PROMPT_STUDIO_LISTEN", "127.0.0.1:18081")
	t.Setenv("PROMPT_STUDIO_ADMIN_LISTEN", "127.0.0.1:18082")
	t.Setenv("PROMPT_STUDIO_TENANT_ENDPOINT", "https://forge-tenant.example")
	t.Setenv("PROMPT_STUDIO_TENANT_SERVICE_API_KEY", strings.Repeat("t", 32))
	t.Setenv("PROMPT_STUDIO_ARTIFACT_ENDPOINT", "https://artifact.example")
	t.Setenv("PROMPT_STUDIO_ARTIFACT_SERVICE_API_KEY", strings.Repeat("a", 32))

	manager, err := conf.NewManager("../conf/server/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	snapshot := manager.Snapshot()
	var cfg Config
	if err := snapshot.Unmarshal(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if snapshot.RunMode != conf.RunModeRelease || snapshot.HTTPServer.Listen == snapshot.HTTPServer.AdminListen ||
		!snapshot.HTTPServer.MetricsEnable || !cfg.DB.AutoMigrate || cfg.Artifact.PutAliasTimeout != 15*time.Second ||
		cfg.Artifact.Timeout != 30*time.Second || cfg.ForgeTenant.Timeout != 15*time.Second ||
		cfg.ReleaseReconcileInterval != 5*time.Second {
		t.Fatalf("unexpected decoded configuration")
	}

	for _, tc := range []struct {
		name   string
		change func(*Config)
		field  string
	}{
		{name: "unsupported driver", change: func(c *Config) { c.DB.Driver = "SQLite" }, field: "DB.Driver"},
		{name: "missing database", change: func(c *Config) { c.DB.DSN = "" }, field: "DB.DSN"},
		{name: "missing tenant credential", change: func(c *Config) { c.ForgeTenant.ServiceAPIKey = "" }, field: "ForgeTenant.ServiceAPIKey"},
		{name: "negative tenant timeout", change: func(c *Config) { c.ForgeTenant.Timeout = -time.Second }, field: "ForgeTenant.Timeout"},
		{name: "invalid artifact endpoint", change: func(c *Config) { c.Artifact.Endpoint = "artifact" }, field: "Artifact.Endpoint"},
		{name: "missing artifact credential", change: func(c *Config) { c.Artifact.ServiceAPIKey = " " }, field: "Artifact.ServiceAPIKey"},
		{name: "negative artifact timeout", change: func(c *Config) { c.Artifact.Timeout = -time.Second }, field: "Artifact.Timeout"},
		{name: "alias timeout exhausts lease", change: func(c *Config) { c.Artifact.PutAliasTimeout = 30 * time.Second }, field: "Artifact.PutAliasTimeout"},
		{name: "negative reconcile interval", change: func(c *Config) { c.ReleaseReconcileInterval = -time.Second }, field: "ReleaseReconcileInterval"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := cfg
			tc.change(&invalid)
			if err := invalid.Validate(); err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("error = %v, want %s", err, tc.field)
			}
		})
	}
}

func TestSetupHTTPRequiresAdminListenerForDiagnostics(t *testing.T) {
	cfg := &conf.Config{RunMode: conf.RunModeRelease, HTTPServer: conf.HTTPServerConfig{PprofEnable: true}}
	if err := SetupHTTP(nil, cfg); err == nil {
		t.Fatal("enabled public pprof without an admin listener")
	}
	cfg.HTTPServer.AdminListen = "127.0.0.1:18082"
	if err := SetupHTTP(nil, cfg); err != nil {
		t.Fatal(err)
	}
}
