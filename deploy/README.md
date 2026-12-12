# Prompt Studio 部署说明

## 前置依赖与版本要求

1. **PostgreSQL 17+**：Prompt Studio 启动时通过 `internal/schema.Init`（`pg_advisory_xact_lock` + GORM `AutoMigrate` + 幂等部分唯一索引）自动初始化 4 张业务表。
2. **`forge-tenant-api` >= `v0.14.0`**（推荐 `v0.15.0+`）：支持租户级 `TenantAction` 鉴权与扁平错误响应。
3. **`artifact-go` >= `v0.5.1`（内网隔离，零代码改动）**：
   - `artifact-go` 必须仅在集群/私网内部可达，**不对外暴露给终端用户**；
   - 在 `artifact-go` 的 `[ForgeTenant]` 配置（或 Helm `forgeTenant.allowedPropagationServices`）中必须显式放行 `prompt-studio` 与 `agentic-kit-api`：
     ```toml
     [ForgeTenant]
     Endpoint = "https://forge-tenant.internal:8443"
     ServiceToken = "${env:ARTIFACT_TENANT_SERVICE_TOKEN}"
     AllowedPropagationServices = ["prompt-studio", "agentic-kit-api"]
     ```

4. **`agentic-kit-api` >= `v0.21.1`**（启用 M2 灰度联动与指标时）：
   - 在 `agentic-kit-api` 的 `[Tenant]` 配置中将 `prompt-studio` 加入 `AllowedPropagationServices = ["prompt-studio", "agentic-kit-api"]`；
   - 配置 `PROMPT_STUDIO_AGENTIC_ENDPOINT` 与可选的 `PROMPT_STUDIO_AGENTIC_SERVICE_API_KEY`。

## 环境变量

| 变量 | 说明 | 默认值 |
|---|---|---|
| `PROMPT_STUDIO_LISTEN` | 业务 HTTP 监听地址 | `127.0.0.1:18081` |
| `PROMPT_STUDIO_ADMIN_LISTEN` | 管理端口（独占 `/metrics`），仅内部监控采集 | `127.0.0.1:18082` |
| `PROMPT_STUDIO_DATABASE_URL` | PostgreSQL DSN | 必填 |
| `PROMPT_STUDIO_TENANT_ENDPOINT` | `forge-tenant-api` 内网地址 | 必填 |
| `PROMPT_STUDIO_TENANT_SERVICE_API_KEY` | Prompt Studio 在 Forge 注册的服务凭据（`ftk_...`） | 必填 |
| `PROMPT_STUDIO_ARTIFACT_ENDPOINT` | `artifact-go` 内网地址 | 必填 |
| `PROMPT_STUDIO_ARTIFACT_SERVICE_API_KEY` | Prompt Studio 调用 `artifact-go` 透传使用的服务凭据（`ftk_...`） | 必填 |
| `PROMPT_STUDIO_LLM_BASE_URL` | 可选，OpenAI 兼容推理端点（含 `/v1`，启用 Playground 与 Golden Set） | 空（关闭） |
| `PROMPT_STUDIO_LLM_API_KEY` | 可选，推理端点凭据 | 空 |
| `PROMPT_STUDIO_LLM_DEFAULT_MODEL` | 可选，默认推理模型 | 空 |
| `PROMPT_STUDIO_AGENTIC_ENDPOINT` | 可选，`agentic-kit-api` 内网地址（启用 Agent 灰度与指标） | 空（关闭） |
| `PROMPT_STUDIO_AGENTIC_SERVICE_API_KEY` | 可选，查询 `/internal/v1/metrics/prompts` 的服务凭据（缺省复用 Forge 服务凭据） | 空 |

## 快速启动

```bash
docker compose -f deploy/docker-compose.yml up --build
```

健康检查：
- 业务口就绪：`GET http://127.0.0.1:18081/readyz`
- 监控指标（仅管理口暴露，业务口返回 404）：`GET http://127.0.0.1:18082/metrics`

## 四方真服务端到端冒烟

当同工作区存在 `forge-tenant-api`、`artifact-go`、`agentic-kit-api`（`v0.21.1+`）时，可直接运行真实四服务联调脚本（覆盖 M1 冻结与 M2 粘性灰度、原子 `defaults` 继承、跨服务指标与回滚/晋升；自动拉起临时 PostgreSQL 17 与 Redis 7.2 并在退出时清理）：

```bash
# 仅跑四方真服务联调（M1 + M2 B 线）
bash scripts/e2e-four-services.sh

# 同时启用真实外部 LLM 联调（Playground + Golden Set + outputSchema + prodRequireEval 门禁）
E2E_LLM_BASE_URL="http://127.0.0.1:3425/v1" E2E_LLM_MODEL="group/fast" bash scripts/e2e-four-services.sh
```
