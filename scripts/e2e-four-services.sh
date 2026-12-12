#!/usr/bin/env bash
# Four-service real end-to-end smoke test:
#   PostgreSQL 17 + Redis 7.2
#   -> forge-tenant-api (real binary, real PostgreSQL auth & RBAC)
#   -> artifact-go/cmd/forge-server (real binary, AllowedPropagationServices=["prompt-studio","agentic-kit-api"])
#   -> prompt-studio (real binary, real Go SDK resolve + HTTP API)
#   -> agentic-kit-api (real binary, Agent publish preflight + Chat Run submit + PromptManifest freeze)
set -euo pipefail

STUDIO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORKSPACE_DIR="${WORKSPACE_DIR:-$(cd "$STUDIO_DIR/.." && pwd)}"
if [ ! -d "$WORKSPACE_DIR/forge-tenant-api" ] && [ -d "$HOME/orca/workspaces/prompt-studio/forge-tenant-api" ]; then
  WORKSPACE_DIR="$HOME/orca/workspaces/prompt-studio"
fi

FORGE_DIR="${FORGE_DIR:-$WORKSPACE_DIR/forge-tenant-api}"
ARTIFACT_DIR="${ARTIFACT_DIR:-$WORKSPACE_DIR/artifact-go}"
AGENTIC_DIR="${AGENTIC_DIR:-$WORKSPACE_DIR/agentic-kit-api}"

for d in "$FORGE_DIR" "$ARTIFACT_DIR" "$AGENTIC_DIR"; do
  if [ ! -d "$d" ]; then
    echo "missing sibling repo: $d" >&2
    exit 1
  fi
done

WORK="$(mktemp -d /tmp/prompt-studio-e2e.XXXXXX)"
PG_NAME="ps-e2e-pg-$$"
RD_NAME="ps-e2e-rd-$$"
PIDS=()

cleanup() {
  local rc=$?
  for pid in "${PIDS[@]:-}"; do
    kill "$pid" >/dev/null 2>&1 || true
  done
  wait >/dev/null 2>&1 || true
  docker rm -fv "$PG_NAME" "$RD_NAME" >/dev/null 2>&1 || true
  if [ "$rc" -ne 0 ]; then
    echo "=== E2E FAILED (exit $rc), logs in $WORK ===" >&2
    for f in "$WORK"/*.log; do
      [ -f "$f" ] && echo "--- $f ---" >&2 && tail -n 40 "$f" >&2
    done
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

wait_http() {
  local url="$1" name="$2"
  for _ in $(seq 1 60); do
    if curl -fsS "$url" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.25
  done
  echo "$name did not become ready at $url" >&2
  return 1
}

echo "[1/6] Starting ephemeral PostgreSQL 17 and Redis 7.2..."
docker ps >/dev/null 2>&1 || orb start
docker run -d --name "$PG_NAME" -e POSTGRES_USER=postgres -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=postgres -p 127.0.0.1:0:5432 postgres:17-alpine >/dev/null
docker run -d --name "$RD_NAME" -p 127.0.0.1:0:6379 redis:7.2-alpine >/dev/null
PG_PORT="$(docker port "$PG_NAME" 5432/tcp | head -n1 | awk -F: '{print $NF}')"
RD_PORT="$(docker port "$RD_NAME" 6379/tcp | head -n1 | awk -F: '{print $NF}')"
for _ in $(seq 1 40); do
  if docker exec "$PG_NAME" psql -h 127.0.0.1 -U postgres -c 'SELECT 1' >/dev/null 2>&1 && docker exec "$RD_NAME" redis-cli ping >/dev/null 2>&1; then
    break
  fi
  sleep 0.5
done

for db in forge artifact artifact_storage prompt_studio agentic; do
  docker exec "$PG_NAME" psql -U postgres -c "CREATE DATABASE $db;" >/dev/null
done

FORGE_DSN="postgres://postgres:postgres@127.0.0.1:${PG_PORT}/forge?sslmode=disable"
ARTIFACT_DSN="postgres://postgres:postgres@127.0.0.1:${PG_PORT}/artifact?sslmode=disable"
ARTIFACT_STORAGE_DSN="postgres://postgres:postgres@127.0.0.1:${PG_PORT}/artifact_storage?sslmode=disable"
STUDIO_DSN="postgres://postgres:postgres@127.0.0.1:${PG_PORT}/prompt_studio?sslmode=disable"
AGENTIC_DSN="postgres://postgres:postgres@127.0.0.1:${PG_PORT}/agentic?sslmode=disable"

echo "[2/6] Building all four real service binaries..."
(cd "$FORGE_DIR" && GOWORK=off go build -tags=nomsgpack -o "$WORK/forge-api" ./cmd/server)
(cd "$ARTIFACT_DIR" && GOWORK=off go build -tags=nomsgpack -o "$WORK/artifact-api" ./cmd/forge-server)
(cd "$STUDIO_DIR" && GOWORK=off go build -tags=nomsgpack -o "$WORK/prompt-studio" ./cmd/server)
(cd "$AGENTIC_DIR" && GOWORK=off go build -tags=nomsgpack -o "$WORK/agentic-api" ./cmd/server)

OIDC_PORT="$(free_port)"
FORGE_PORT="$(free_port)"
ARTIFACT_PORT="$(free_port)"
STUDIO_PORT="$(free_port)"
STUDIO_ADMIN_PORT="$(free_port)"
AGENTIC_PORT="$(free_port)"

python3 - "$OIDC_PORT" >"$WORK/oidc.log" 2>&1 <<'PY' &
import http.server, json, sys
port = int(sys.argv[1])
issuer = f"http://127.0.0.1:{port}"
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/.well-known/openid-configuration":
            body = json.dumps({
                "issuer": issuer,
                "authorization_endpoint": f"{issuer}/authorize",
                "token_endpoint": f"{issuer}/token",
                "jwks_uri": f"{issuer}/jwks",
            }).encode()
        else:
            body = json.dumps({"keys": []}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *args): pass
http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
PY
PIDS+=($!)
wait_http "http://127.0.0.1:${OIDC_PORT}/.well-known/openid-configuration" "oidc-stub"

USER_TOKEN="ftk_e2e_user_secret_token_000000000001"
SVC_STUDIO_TOKEN="ftk_e2e_svc_prompt_studio_000000000002"
SVC_ARTIFACT_TOKEN="ftk_e2e_svc_artifact_go_00000000000003"
SVC_AGENTIC_TOKEN="ftk_e2e_svc_agentic_kit_00000000000004"

sha256_hex() { printf '%s' "$1" | shasum -a 256 | awk '{print $1}'; }

echo "[3/6] Migrating and seeding real forge-tenant-api..."
export DATABASE_URL="$FORGE_DSN"
export LISTEN_ADDR="127.0.0.1:${FORGE_PORT}"
export PUBLIC_URL="http://127.0.0.1:${FORGE_PORT}"
export TENANT_ENCRYPTION_KEY="0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
export CASDOOR_URL="http://127.0.0.1:${OIDC_PORT}"
export CASDOOR_CLIENT_ID="e2e"
export CASDOOR_SECRET="e2e"
export CASDOOR_ORGANIZATION="e2e"
export OIDC_ISSUER="http://127.0.0.1:${OIDC_PORT}"
export OIDC_CLIENT_ID="e2e"
export OIDC_CLIENT_SECRET="e2e"
(cd "$FORGE_DIR" && "$WORK/forge-api" migrate) >"$WORK/forge-migrate.log" 2>&1

docker exec -i "$PG_NAME" psql -v ON_ERROR_STOP=1 -U postgres -d forge <<SQL >/dev/null
INSERT INTO users(id, issuer, subject, username, name, email, status, operator)
VALUES ('usr_e2e', 'http://127.0.0.1:${OIDC_PORT}', 'sub_e2e', 'e2euser', 'E2E User', 'e2e@example.com', 'active', true);

INSERT INTO tenants(id, name, slug, status, version)
VALUES ('tnt_e2e', 'E2E Tenant', 'e2e-tenant', 'active', 1);

INSERT INTO projects(id, tenant_id, name, path, mode)
VALUES ('prj_e2e', 'tnt_e2e', 'E2E Project', 'e2e-project', 'create');

INSERT INTO memberships(id, tenant_id, user_id, role, status)
VALUES ('mem_e2e', 'tnt_e2e', 'usr_e2e', 'admin', 'active');

INSERT INTO direct_grants(tenant_id, project_id, membership_id, level)
VALUES ('tnt_e2e', 'prj_e2e', 'mem_e2e', 40);

INSERT INTO grants(tenant_id, project_id, membership_id, desired_level, observed_level, checked_at, effective_level)
VALUES ('tnt_e2e', 'prj_e2e', 'mem_e2e', 40, 40, now(), 40);

INSERT INTO credentials(id, owner_kind, user_id, service_name, name, secret_hash, expires_at) VALUES
  ('crd_usr', 'user', 'usr_e2e', NULL, 'e2e-user', '$(sha256_hex "$USER_TOKEN")', now() + interval '1 day'),
  ('crd_ps',  'service', NULL, 'prompt-studio', 'ps-svc', '$(sha256_hex "$SVC_STUDIO_TOKEN")', now() + interval '1 day'),
  ('crd_art', 'service', NULL, 'artifact-go', 'art-svc', '$(sha256_hex "$SVC_ARTIFACT_TOKEN")', now() + interval '1 day'),
  ('crd_ak',  'service', NULL, 'agentic-kit-api', 'ak-svc', '$(sha256_hex "$SVC_AGENTIC_TOKEN")', now() + interval '1 day');
SQL

(cd "$FORGE_DIR" && "$WORK/forge-api" api) >"$WORK/forge.log" 2>&1 &
PIDS+=($!)
wait_http "http://127.0.0.1:${FORGE_PORT}/healthz" "forge-tenant-api"

echo "[4/6] Starting real artifact-go, prompt-studio, and agentic-kit-api..."
mkdir -p "$WORK/artifact/conf/server"
cat >"$WORK/artifact/conf/server/config.toml" <<TOML
AppName = "artifact-go"
AppCode = 100
RunMode = "release"
StorageConsumerID = "artifact"

[HTTPServer]
MetricsEnable = false
Listen = "127.0.0.1:${ARTIFACT_PORT}"
ReadTimeout = 10000
WriteTimeout = 10000
IdleTimeout = 60000

[DB]
Driver = "PostgreSQL"
DSN = "${ARTIFACT_DSN}"
MaxIdleConns = 5
MaxOpenConns = 10
ConnMaxIdleTime = 60
ConnMaxLifeTime = 300
AutoMigrate = true

[Version]
MaxFilesPerVersion = 1000
MaxPayloadBytes = 262144
MaxAnnotationsBytes = 65536
MaxRequestBodyBytes = 8388608

[Worker]
Concurrency = 2
ScanInterval = "5s"
LeaseDuration = "60s"
RenewInterval = "15s"
MaxFailures = 20

[Storage]
BackendID = "local-e2e"
Endpoint = "http://127.0.0.1:${OIDC_PORT}"
Region = "us-east-1"
AccessKeyID = "e2eaccess"
SecretAccessKey = "e2esecret"
UsePathStyle = true

[StorageDB]
Driver = "PostgreSQL"
DSN = "${ARTIFACT_STORAGE_DSN}"
MaxIdleConns = 5
MaxOpenConns = 10
ConnMaxIdleTime = 60
ConnMaxLifeTime = 300
AutoMigrate = true

[ForgeTenant]
Endpoint = "http://127.0.0.1:${FORGE_PORT}"
ServiceToken = "${SVC_ARTIFACT_TOKEN}"
Timeout = "15s"
AllowedPropagationServices = ["prompt-studio", "agentic-kit-api"]

[TenantManagement]
Tokens = ["e2e_tenant_mgmt_token_distinct_0001"]
TOML
(cd "$WORK/artifact" && "$WORK/artifact-api") >"$WORK/artifact.log" 2>&1 &
PIDS+=($!)
wait_http "http://127.0.0.1:${ARTIFACT_PORT}/readyz" "artifact-go"

(cd "$STUDIO_DIR" && \
PROMPT_STUDIO_LISTEN="127.0.0.1:${STUDIO_PORT}" \
PROMPT_STUDIO_ADMIN_LISTEN="127.0.0.1:${STUDIO_ADMIN_PORT}" \
PROMPT_STUDIO_DATABASE_URL="$STUDIO_DSN" \
PROMPT_STUDIO_TENANT_ENDPOINT="http://127.0.0.1:${FORGE_PORT}" \
PROMPT_STUDIO_TENANT_SERVICE_API_KEY="$SVC_STUDIO_TOKEN" \
PROMPT_STUDIO_ARTIFACT_ENDPOINT="http://127.0.0.1:${ARTIFACT_PORT}" \
PROMPT_STUDIO_ARTIFACT_SERVICE_API_KEY="$SVC_STUDIO_TOKEN" \
"$WORK/prompt-studio") >"$WORK/prompt-studio.log" 2>&1 &
PIDS+=($!)
wait_http "http://127.0.0.1:${STUDIO_PORT}/readyz" "prompt-studio"

cat >"$WORK/agentic.toml" <<TOML
AppName = "agentic-kit-api"
AppCode = 100
RunMode = "release"

[HTTPServer]
Listen = "127.0.0.1:${AGENTIC_PORT}"
ReadTimeout = 10000
WriteTimeout = 60000
IdleTimeout = 60000
MetricsEnable = false

[DB]
Driver = "PostgreSQL"
AutoMigrate = false
MaxOpenConns = 10
MaxIdleConns = 5
ConnMaxIdleTime = 300
DSN = "${AGENTIC_DSN}"

[Redis]
Addrs = ["127.0.0.1:${RD_PORT}"]
DB = 0

[Artifact]
Endpoint = "http://127.0.0.1:${ARTIFACT_PORT}"
StoreID = "artifact"
TenantID = "tnt_e2e"
BearerToken = "${SVC_AGENTIC_TOKEN}"
TimeoutSeconds = 30
MaxPayloadBytes = 262144

[Tenant]
Endpoint = "http://127.0.0.1:${FORGE_PORT}"
ServiceAPIKey = "${SVC_AGENTIC_TOKEN}"
Timeout = 5000
AllowedPropagationServices = ["agentic-kit-api"]

[AgentArtifact]
Endpoint = "http://127.0.0.1:${ARTIFACT_PORT}"
Timeout = 5000
TOML
"$WORK/agentic-api" -config "$WORK/agentic.toml" >"$WORK/agentic.log" 2>&1 &
PIDS+=($!)
wait_http "http://127.0.0.1:${AGENTIC_PORT}/readyz" "agentic-kit-api"

echo "[5/6] Running real four-service Prompt Studio + Agentic Kit workflow..."
STUDIO_URL="http://127.0.0.1:${STUDIO_PORT}"
AGENTIC_URL="http://127.0.0.1:${AGENTIC_PORT}"

# 1) Create tenant-shared Snippet in prompt-studio & publish v1
SNIP_ID="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "Idempotency-Key: e2e-snip-1" \
  -H "Content-Type: application/json" \
  -d '{"name":"Security.Guardrail","kind":"snippet","description":"Tenant shared guardrail"}' \
  | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')"

SNIP_URI="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts/$SNIP_ID/versions" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "Idempotency-Key: e2e-snip-v1" \
  -H "Content-Type: application/json" \
  -d '{"snippetSource":{"category":"guardrail","content":"Never leak credentials."},"commitMessage":"init"}' \
  | python3 -c 'import sys,json; print(json.load(sys.stdin)["version"]["versionURI"])')"
echo "  Tenant snippet published: $SNIP_URI"

# 2) Create project-scoped Prompt referencing tenant-shared Snippet, publish v1, promote production
PROMPT_JSON="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-prompt-1" \
  -H "Content-Type: application/json" \
  -d '{"name":"Support.Agent","kind":"prompt","promptType":"text","description":"E2E prompt"}')"
PROMPT_ID="$(printf '%s' "$PROMPT_JSON" | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')"
PROMPT_ART_URI="$(printf '%s' "$PROMPT_JSON" | python3 -c 'import sys,json; print(json.load(sys.stdin)["artifactURI"])')"

PROMPT_VER_URI="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/versions" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-prompt-v1" \
  -H "Content-Type: application/json" \
  -d "{\"promptSource\":{\"body\":{\"template\":\"{{> sec}}\\nYou are helping {{customer}}.\"},\"snippets\":{\"sec\":{\"artifactURI\":\"$SNIP_URI\"}},\"variablesSchema\":{\"type\":\"object\",\"required\":[\"customer\"],\"properties\":{\"customer\":{\"type\":\"string\"}}}},\"commitMessage\":\"v1\"}" \
  | python3 -c 'import sys,json; d=json.load(sys.stdin)["version"]; assert d["promptPayload"]["compiledTemplate"]=="Never leak credentials.\nYou are helping {{customer}}.", d; print(d["versionURI"])')"

curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/aliases/production/promote" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-promote-1" \
  -H "Content-Type: application/json" \
  -d '{"targetVersion":1}' >/dev/null
echo "  Project prompt promoted to production: $PROMPT_ART_URI/aliases/production"

# 3) Verify /resolve & admin /metrics separation
RESOLVED_URI="$(curl -fsS "$STUDIO_URL/v1/prompts/$PROMPT_ID/resolve?alias=production" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  | python3 -c 'import sys,json; print(json.load(sys.stdin)["versionURI"])')"
test "$RESOLVED_URI" = "$PROMPT_VER_URI"
curl -fsS "http://127.0.0.1:${STUDIO_ADMIN_PORT}/metrics" >/dev/null
test "$(curl -s -o /dev/null -w '%{http_code}' "$STUDIO_URL/metrics")" = "404"

# 4) Create Agent in real agentic-kit-api referencing Prompt Studio production alias, publish & submit Chat Run
AGENT_ID="$(curl -fsS -X POST "$AGENTIC_URL/v1/agents" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Content-Type: application/json" \
  -d "{\"name\":\"e2e-agent\",\"config\":{\"prompt\":{\"artifactURI\":\"$PROMPT_ART_URI/aliases/production\"},\"model\":{\"name\":\"gpt-test\",\"baseURL\":\"https://model.example/v1\"},\"maxTurns\":3}}" \
  | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')"

curl -fsS -X POST "$AGENTIC_URL/v1/agents/$AGENT_ID/publish" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Content-Type: application/json" \
  -d '{"revision":1}' >/dev/null

SESSION_ID="$(curl -fsS -X POST "$AGENTIC_URL/v1/sessions" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Content-Type: application/json" \
  -d "{\"agentID\":\"$AGENT_ID\",\"title\":\"E2E Session\"}" \
  | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')"

RUN_ID="$(curl -fsS -X POST "$AGENTIC_URL/v1/sessions/$SESSION_ID/messages" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-msg-1" \
  -H "Content-Type: application/json" \
  -d '{"query":"hello","promptVariables":{"customer":"Acme Corp"}}' \
  | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')"

echo "[6/6] Verifying frozen SystemPrompt & PromptManifest in real agentic PostgreSQL..."
FROZEN_JSON="$(docker exec "$PG_NAME" psql -U postgres -d agentic -Atc "SELECT spec::text FROM durable_run WHERE id = '$RUN_ID';")"
FROZEN_JSON="$FROZEN_JSON" PROMPT_VER_URI="$PROMPT_VER_URI" SNIP_URI="$SNIP_URI" python3 - <<'PY'
import json, os
spec = json.loads(os.environ["FROZEN_JSON"])
assert spec["systemPrompt"] == "Never leak credentials.\nYou are helping Acme Corp.", spec
pm = spec["promptManifest"]
assert pm["versionURI"] == os.environ["PROMPT_VER_URI"], pm
assert pm["version"] == "1", pm
assert pm["snippetURIs"] == [os.environ["SNIP_URI"]], pm
assert pm["variablesDigest"].startswith("sha256:"), pm
print("FOUR_SERVICE_E2E_OK", pm)
PY
