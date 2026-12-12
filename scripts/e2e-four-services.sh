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

echo "[1/8] Starting ephemeral PostgreSQL 17 and Redis 7.2..."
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

echo "[2/8] Building all four real service binaries..."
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

echo "[3/8] Migrating and seeding real forge-tenant-api..."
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

echo "[4/8] Starting real artifact-go, prompt-studio, and agentic-kit-api..."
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
PROMPT_STUDIO_AGENTIC_ENDPOINT="http://127.0.0.1:${AGENTIC_PORT}" \
PROMPT_STUDIO_AGENTIC_SERVICE_API_KEY="$SVC_STUDIO_TOKEN" \
PROMPT_STUDIO_LLM_BASE_URL="${E2E_LLM_BASE_URL:-}" \
PROMPT_STUDIO_LLM_API_KEY="${E2E_LLM_API_KEY:-}" \
PROMPT_STUDIO_LLM_DEFAULT_MODEL="${E2E_LLM_MODEL:-}" \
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
AllowedPropagationServices = ["prompt-studio", "agentic-kit-api"]

[AgentArtifact]
Endpoint = "http://127.0.0.1:${ARTIFACT_PORT}"
Timeout = 5000
TOML
"$WORK/agentic-api" -config "$WORK/agentic.toml" >"$WORK/agentic.log" 2>&1 &
PIDS+=($!)
wait_http "http://127.0.0.1:${AGENTIC_PORT}/readyz" "agentic-kit-api"

echo "[5/8] Running real four-service M1 workflow (Prompt Studio + Agentic Kit)..."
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
PROMPT_ART_ID="$(printf '%s' "$PROMPT_JSON" | python3 -c 'import sys,json; print(json.load(sys.stdin)["artifactID"])')"
PROMPT_ART_URI="$(printf '%s' "$PROMPT_JSON" | python3 -c 'import sys,json; print(json.load(sys.stdin)["artifactURI"])')"

PROMPT_VER_URI="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/versions" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-prompt-v1" \
  -H "Content-Type: application/json" \
  -d "{\"promptSource\":{\"body\":{\"template\":\"{{> sec}}\\n[v1 {{tone}}] You are helping {{customer}}.\"},\"snippets\":{\"sec\":{\"artifactURI\":\"$SNIP_URI\"}},\"variablesSchema\":{\"type\":\"object\",\"required\":[\"customer\",\"tone\"],\"properties\":{\"customer\":{\"type\":\"string\"},\"tone\":{\"type\":\"string\"}}}},\"commitMessage\":\"v1\"}" \
  | python3 -c 'import sys,json; d=json.load(sys.stdin)["version"]; assert d["promptPayload"]["compiledTemplate"]=="Never leak credentials.\n[v1 {{tone}}] You are helping {{customer}}.", d; print(d["versionURI"])')"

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

# 4) Create Agent in real agentic-kit-api referencing Prompt Studio production alias + static defaults, publish & submit Chat Run
AGENT_ID="$(curl -fsS -X POST "$AGENTIC_URL/v1/agents" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Content-Type: application/json" \
  -d "{\"name\":\"e2e-agent\",\"config\":{\"prompt\":{\"artifactURI\":\"$PROMPT_ART_URI/aliases/production\",\"defaults\":{\"tone\":\"concise\"}},\"model\":{\"name\":\"gpt-test\",\"baseURL\":\"https://model.example/v1\"},\"maxTurns\":3}}" \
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

echo "[6/8] Verifying frozen M1 SystemPrompt & PromptManifest in real agentic PostgreSQL..."
FROZEN_JSON="$(docker exec "$PG_NAME" psql -U postgres -d agentic -Atc "SELECT spec::text FROM durable_run WHERE id = '$RUN_ID';")"
FROZEN_JSON="$FROZEN_JSON" PROMPT_VER_URI="$PROMPT_VER_URI" SNIP_URI="$SNIP_URI" python3 - <<'PY'
import json, os
spec = json.loads(os.environ["FROZEN_JSON"])
assert spec["systemPrompt"] == "Never leak credentials.\n[v1 concise] You are helping Acme Corp.", spec
pm = spec["promptManifest"]
assert pm["versionURI"] == os.environ["PROMPT_VER_URI"], pm
assert pm["version"] == "1", pm
assert pm["snippetURIs"] == [os.environ["SNIP_URI"]], pm
assert pm["variablesDigest"].startswith("sha256:"), pm
print("  M1 frozen manifest verified:", pm["versionURI"])
PY

echo "[7/8] Running real four-service M2 B-Line (Agent Canary Rollout, Atomic Defaults Inheritance, Sticky Routing & Metrics)..."
PROMPT_V2_URI="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/versions" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-prompt-v2" \
  -H "Content-Type: application/json" \
  -d "{\"promptSource\":{\"body\":{\"template\":\"{{> sec}}\\n[v2 {{tone}}] You are helping {{customer}}.\"},\"snippets\":{\"sec\":{\"artifactURI\":\"$SNIP_URI\"}},\"variablesSchema\":{\"type\":\"object\",\"required\":[\"customer\",\"tone\"],\"properties\":{\"customer\":{\"type\":\"string\"},\"tone\":{\"type\":\"string\"}}}},\"commitMessage\":\"v2\"}" \
  | python3 -c 'import sys,json; print(json.load(sys.stdin)["version"]["versionURI"])')"

# Start 50% canary rollout via real prompt-studio -> real agentic-kit-api (omitting promptDefaults to verify atomic defaults inheritance!)
START_ROLLOUT="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/agent-rollout" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-rollout-start" \
  -H "Content-Type: application/json" \
  -d "{\"agentId\":\"$AGENT_ID\",\"action\":\"agent_canary_start\",\"expectedRolloutRevision\":0,\"targetVersion\":2,\"canaryWeight\":50,\"reason\":\"e2e start canary\"}")"
RES="$START_ROLLOUT" python3 - <<'PY'
import json, os
d = json.loads(os.environ["RES"])
assert d["audit"]["action"] == "agent_canary_start" and d["audit"]["status"] == "succeeded", d
assert d["agent"]["canaryWeight"] == 50 and d["agent"]["rolloutRevision"] == 1, d
assert d["agent"]["canaryVersion"] and d["agent"]["canaryVersion"] != d["agent"]["publishedVersion"], d
print(f"  Canary started: primary=v{d['agent']['publishedVersion']} canary=v{d['agent']['canaryVersion']} weight={d['agent']['canaryWeight']}%")
PY

# Create chat sessions until we observe BOTH primary and canary sticky buckets
PRIMARY_SID=""
CANARY_SID=""
for i in $(seq 1 40); do
  SJSON="$(curl -fsS -X POST "$AGENTIC_URL/v1/sessions" \
    -H "Authorization: Bearer $USER_TOKEN" \
    -H "x-forge-tenant-id: tnt_e2e" \
    -H "x-forge-project-id: prj_e2e" \
    -H "Content-Type: application/json" \
    -d "{\"agentID\":\"$AGENT_ID\",\"title\":\"Bucket Probe $i\"}")"
  SID="$(printf '%s' "$SJSON" | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')"
  BUCKET="$(printf '%s' "$SJSON" | python3 -c 'import sys,json; print(json.load(sys.stdin)["routingBucket"])')"
  if [ "$BUCKET" = "primary" ] && [ -z "$PRIMARY_SID" ]; then PRIMARY_SID="$SID"; fi
  if [ "$BUCKET" = "canary" ] && [ -z "$CANARY_SID" ]; then CANARY_SID="$SID"; fi
  if [ -n "$PRIMARY_SID" ] && [ -n "$CANARY_SID" ]; then break; fi
done
test -n "$PRIMARY_SID" && test -n "$CANARY_SID"

PRIMARY_RUN_ID="$(curl -fsS -X POST "$AGENTIC_URL/v1/sessions/$PRIMARY_SID/messages" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-msg-primary" \
  -H "Content-Type: application/json" \
  -d '{"query":"hello primary","promptVariables":{"customer":"Primary Co"}}' \
  | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')"

CANARY_RUN_ID="$(curl -fsS -X POST "$AGENTIC_URL/v1/sessions/$CANARY_SID/messages" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-msg-canary" \
  -H "Content-Type: application/json" \
  -d '{"query":"hello canary","promptVariables":{"customer":"Canary Co"}}' \
  | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')"

PRIMARY_ROW="$(docker exec "$PG_NAME" psql -U postgres -d agentic -Atc "SELECT json_build_object('bucket', routing_bucket, 'spec', spec)::text FROM durable_run WHERE id = '$PRIMARY_RUN_ID';")"
CANARY_ROW="$(docker exec "$PG_NAME" psql -U postgres -d agentic -Atc "SELECT json_build_object('bucket', routing_bucket, 'spec', spec)::text FROM durable_run WHERE id = '$CANARY_RUN_ID';")"
PRIMARY_ROW="$PRIMARY_ROW" CANARY_ROW="$CANARY_ROW" PROMPT_VER_URI="$PROMPT_VER_URI" PROMPT_V2_URI="$PROMPT_V2_URI" python3 - <<'PY'
import json, os
p = json.loads(os.environ["PRIMARY_ROW"])
c = json.loads(os.environ["CANARY_ROW"])
assert p["bucket"] == "primary" and p["spec"]["systemPrompt"] == "Never leak credentials.\n[v1 concise] You are helping Primary Co.", p
assert p["spec"]["promptManifest"]["version"] == "1" and p["spec"]["promptManifest"]["versionURI"] == os.environ["PROMPT_VER_URI"], p
assert c["bucket"] == "canary" and c["spec"]["systemPrompt"] == "Never leak credentials.\n[v2 concise] You are helping Canary Co.", c
assert c["spec"]["promptManifest"]["version"] == "2" and c["spec"]["promptManifest"]["versionURI"] == os.environ["PROMPT_V2_URI"], c
print("  Sticky primary/canary routing & atomic prompt.defaults inheritance verified!")
PY

# Mark runs completed so we can also test metrics successRate + forced rollback migration of idle canary session!
docker exec "$PG_NAME" psql -v ON_ERROR_STOP=1 -U postgres -d agentic -c "UPDATE durable_run SET status='Completed', finished_at=clock_timestamp(), tokens_used=120, cost_usd=0.002 WHERE id IN ('$RUN_ID','$PRIMARY_RUN_ID','$CANARY_RUN_ID');" >/dev/null

# Query real prompt-studio GET /v1/prompts/:id/metrics -> real agentic-kit-api GET /internal/v1/metrics/prompts
METRICS_JSON="$(curl -fsS "$STUDIO_URL/v1/prompts/$PROMPT_ID/metrics?agentId=$AGENT_ID" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e")"
METRICS_JSON="$METRICS_JSON" PROMPT_ART_ID="$PROMPT_ART_ID" AGENT_ID="$AGENT_ID" python3 - <<'PY'
import json, os
m = json.loads(os.environ["METRICS_JSON"])
assert m["artifactID"] == os.environ["PROMPT_ART_ID"], m
by_key = {(i["promptVersion"], i["agentVersion"], i["routingBucket"]): i for i in m["items"]}
primary_runs = sum(i["runCount"] for i in m["items"] if i["promptVersion"] == "1" and i["routingBucket"] == "primary")
canary_items = [i for i in m["items"] if i["promptVersion"] == "2" and i["routingBucket"] == "canary"]
assert primary_runs >= 2, m
assert len(canary_items) == 1 and canary_items[0]["runCount"] == 1, m
assert canary_items[0]["totalTokens"] == 120 and canary_items[0]["successRate"] == 1.0, m
print("  Cross-service prompt metrics verified:", list(by_key.keys()))
PY

# Adjust -> Force Rollback -> Promote via real prompt-studio -> real agentic-kit-api
curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/agent-rollout" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-rollout-adjust" \
  -H "Content-Type: application/json" \
  -d "{\"agentId\":\"$AGENT_ID\",\"action\":\"agent_canary_adjust\",\"expectedRolloutRevision\":1,\"canaryWeight\":80}" \
  | python3 -c 'import sys,json; d=json.load(sys.stdin); assert d["agent"]["canaryWeight"]==80 and d["agent"]["rolloutRevision"]==2, d'

ROLLBACK_JSON="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/agent-rollout" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-rollout-rollback" \
  -H "Content-Type: application/json" \
  -d "{\"agentId\":\"$AGENT_ID\",\"action\":\"agent_canary_rollback\",\"expectedRolloutRevision\":2,\"canaryWeight\":0,\"forceMigrateActiveSessions\":true,\"reason\":\"e2e forced rollback\"}")"
RES="$ROLLBACK_JSON" python3 - <<'PY'
import json, os
d = json.loads(os.environ["RES"])
assert d["agent"]["canaryWeight"] == 0 and d["agent"]["rolloutRevision"] == 3, d
assert d["migratedSessions"] >= 1, d
print(f"  Forced rollback verified: migratedSessions={d['migratedSessions']}")
PY

PROMOTE_ROLLOUT="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/agent-rollout" \
  -H "Authorization: Bearer $USER_TOKEN" \
  -H "x-forge-tenant-id: tnt_e2e" \
  -H "x-forge-project-id: prj_e2e" \
  -H "Idempotency-Key: e2e-rollout-promote" \
  -H "Content-Type: application/json" \
  -d "{\"agentId\":\"$AGENT_ID\",\"action\":\"agent_canary_promote\",\"expectedRolloutRevision\":3,\"reason\":\"e2e promote canary\"}")"
RES="$PROMOTE_ROLLOUT" python3 - <<'PY'
import json, os
d = json.loads(os.environ["RES"])
assert d["audit"]["action"] == "agent_canary_promote" and d["audit"]["status"] == "succeeded", d
assert d["agent"]["canaryVersion"] is None and d["agent"]["canaryWeight"] == 0 and d["agent"]["rolloutRevision"] == 4, d
print(f"  Canary promoted cleanly: publishedVersion=v{d['agent']['publishedVersion']}")
PY

if [ -n "${E2E_LLM_BASE_URL:-}" ]; then
  echo "[8/8] Running real external LLM E2E (Playground + Golden Set + outputSchema + prodRequireEval gate)..."
  LLM_MODEL="${E2E_LLM_MODEL:-group/fast}"

  # Enable prodRequireEval on the project prompt
  curl -fsS -X PATCH "$STUDIO_URL/v1/prompts/$PROMPT_ID" \
    -H "Authorization: Bearer $USER_TOKEN" \
    -H "x-forge-tenant-id: tnt_e2e" \
    -H "x-forge-project-id: prj_e2e" \
    -H "Idempotency-Key: e2e-enable-eval" \
    -H "Content-Type: application/json" \
    -d '{"prodRequireEval":true}' \
    | python3 -c 'import sys,json; assert json.load(sys.stdin)["prodRequireEval"] is True'

  # Publish v3 designed for deterministic real-LLM grading
  curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/versions" \
    -H "Authorization: Bearer $USER_TOKEN" \
    -H "x-forge-tenant-id: tnt_e2e" \
    -H "x-forge-project-id: prj_e2e" \
    -H "Idempotency-Key: e2e-prompt-v3" \
    -H "Content-Type: application/json" \
    -d "{\"promptSource\":{\"body\":{\"template\":\"{{> sec}}\\nYou are helping {{customer}} in a {{tone}} tone. In every reply you MUST include the exact code ALPHA-9.\"},\"snippets\":{\"sec\":{\"artifactURI\":\"$SNIP_URI\"}},\"variablesSchema\":{\"type\":\"object\",\"required\":[\"customer\",\"tone\"],\"properties\":{\"customer\":{\"type\":\"string\"},\"tone\":{\"type\":\"string\"}}}},\"commitMessage\":\"v3 eval target\"}" >/dev/null

  # 1) Playground matrix comparing v1 vs v3 on real external LLM
  PG_RES="$(curl -fsS -X POST "$STUDIO_URL/v1/playground/run" \
    -H "Authorization: Bearer $USER_TOKEN" \
    -H "x-forge-tenant-id: tnt_e2e" \
    -H "x-forge-project-id: prj_e2e" \
    -H "Content-Type: application/json" \
    -d "{\"targets\":[{\"label\":\"v1\",\"assetId\":\"$PROMPT_ID\",\"versionNumber\":1},{\"label\":\"v3\",\"assetId\":\"$PROMPT_ID\",\"versionNumber\":3}],\"models\":[{\"model\":\"$LLM_MODEL\",\"temperature\":0,\"maxTokens\":256}],\"variables\":{\"customer\":\"Acme\",\"tone\":\"concise\"},\"userInput\":\"Say hello briefly.\"}")"
  RES="$PG_RES" python3 - <<'PY'
import json, os
d = json.loads(os.environ["RES"])
assert len(d["cells"]) == 2, d
for cell in d["cells"]:
    assert not cell.get("error"), cell
    assert cell.get("output") and cell["totalTokens"] > 0, cell
assert "ALPHA-9" in d["cells"][1]["output"], d["cells"][1]
print(f"  Real LLM Playground verified: model={d['cells'][0]['model']} tokens={[c['totalTokens'] for c in d['cells']]} latencyMs={[c['latencyMs'] for c in d['cells']]}")
PY

  # 2) Verify production promote to v3 is blocked with 409 EvalGateFailed before eval
  GATE_CODE="$(curl -s -o "$WORK/gate.json" -w '%{http_code}' -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/aliases/production/promote" \
    -H "Authorization: Bearer $USER_TOKEN" \
    -H "x-forge-tenant-id: tnt_e2e" \
    -H "x-forge-project-id: prj_e2e" \
    -H "Idempotency-Key: e2e-promote-v3-blocked" \
    -H "Content-Type: application/json" \
    -d '{"targetVersion":3}')"
  test "$GATE_CODE" = "409"
  python3 -c 'import json; d=json.load(open("'"$WORK/gate.json"'")); assert d["code"]=="EvalGateFailed", d'

  # 3) Run Golden Set eval on v3 (with baseline v1) against real external LLM
  EVAL_RES="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/versions/3/evals/golden" \
    -H "Authorization: Bearer $USER_TOKEN" \
    -H "x-forge-tenant-id: tnt_e2e" \
    -H "x-forge-project-id: prj_e2e" \
    -H "Idempotency-Key: e2e-eval-v3" \
    -H "Content-Type: application/json" \
    -d "{\"model\":\"$LLM_MODEL\",\"temperature\":0,\"maxTokens\":256,\"baselineVersion\":1,\"cases\":[{\"id\":\"contains-tag\",\"grader\":\"contains\",\"expected\":\"ALPHA-9\",\"variables\":{\"customer\":\"Acme\",\"tone\":\"concise\"},\"userInput\":\"Greet the customer and include the required code.\"},{\"id\":\"non-empty\",\"grader\":\"non_empty\",\"variables\":{\"customer\":\"Beta\",\"tone\":\"brief\"},\"userInput\":\"Acknowledge the request.\"}]}")"
  EVAL_ID="$(RES="$EVAL_RES" python3 - <<'PY'
import json, os
d = json.loads(os.environ["RES"])
assert d["status"] == "passed", d
assert d["summary"]["passedCount"] == 2 and d["summary"]["llmSuccesses"] == 4, d
print(d["id"])
PY
)"
  echo "  Real LLM Golden Set passed: evalID=$EVAL_ID"

  # 4) Promote v3 now succeeds and records evalRunId in audit
  PROM_V3="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts/$PROMPT_ID/aliases/production/promote" \
    -H "Authorization: Bearer $USER_TOKEN" \
    -H "x-forge-tenant-id: tnt_e2e" \
    -H "x-forge-project-id: prj_e2e" \
    -H "Idempotency-Key: e2e-promote-v3-pass" \
    -H "Content-Type: application/json" \
    -d '{"targetVersion":3}')"
  PROM_V3="$PROM_V3" EVAL_ID="$EVAL_ID" python3 - <<'PY'
import json, os
d = json.loads(os.environ["PROM_V3"])
assert d["status"] == "succeeded" and d["evalRunId"] == os.environ["EVAL_ID"], d
print("  Production promote unlocked with evalRunId:", d["evalRunId"])
PY

  # 5) Real LLM chat prompt with outputSchema + json_schema grader
  CHAT_ID="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts" \
    -H "Authorization: Bearer $USER_TOKEN" \
    -H "x-forge-tenant-id: tnt_e2e" \
    -H "x-forge-project-id: prj_e2e" \
    -H "Idempotency-Key: e2e-chat-1" \
    -H "Content-Type: application/json" \
    -d '{"name":"Structured.Classifier","kind":"prompt","promptType":"chat","description":"Structured JSON chat prompt"}' \
    | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')"

  curl -fsS -X POST "$STUDIO_URL/v1/prompts/$CHAT_ID/versions" \
    -H "Authorization: Bearer $USER_TOKEN" \
    -H "x-forge-tenant-id: tnt_e2e" \
    -H "x-forge-project-id: prj_e2e" \
    -H "Idempotency-Key: e2e-chat-v1" \
    -H "Content-Type: application/json" \
    -d '{"promptSource":{"body":{"messages":[{"role":"system","template":"Return strictly valid JSON with a status field set to ok and no markdown fences."},{"role":"user","template":"Check service {{svc}}."}]},"variablesSchema":{"type":"object","required":["svc"],"properties":{"svc":{"type":"string"}}},"outputSchema":{"type":"object","required":["status"],"properties":{"status":{"type":"string","enum":["ok"]}},"additionalProperties":false}},"commitMessage":"v1"}' >/dev/null

  CHAT_EVAL="$(curl -fsS -X POST "$STUDIO_URL/v1/prompts/$CHAT_ID/versions/1/evals/golden" \
    -H "Authorization: Bearer $USER_TOKEN" \
    -H "x-forge-tenant-id: tnt_e2e" \
    -H "x-forge-project-id: prj_e2e" \
    -H "Idempotency-Key: e2e-chat-eval-1" \
    -H "Content-Type: application/json" \
    -d "{\"model\":\"$LLM_MODEL\",\"temperature\":0,\"maxTokens\":256,\"cases\":[{\"id\":\"json-ok\",\"grader\":\"json_schema\",\"expectedSchema\":{\"type\":\"object\",\"required\":[\"status\"],\"properties\":{\"status\":{\"type\":\"string\",\"enum\":[\"ok\"]}},\"additionalProperties\":false},\"variables\":{\"svc\":\"billing\"}}]}")"
  RES="$CHAT_EVAL" python3 - <<'PY'
import json, os
d = json.loads(os.environ["RES"])
assert d["status"] == "passed" and d["summary"]["passedCount"] == 1, d
print("  Real LLM structured chat outputSchema + json_schema grader passed:", d["summary"]["results"][0]["output"])
PY
  echo "FOUR_SERVICE_AND_REAL_LLM_E2E_OK"
else
  echo "[8/8] Skipping real external LLM E2E (set E2E_LLM_BASE_URL to enable)."
  echo "FOUR_SERVICE_E2E_OK"
fi
