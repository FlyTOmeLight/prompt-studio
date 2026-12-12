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

## 必填环境变量

| 变量 | 说明 | 默认值 |
|---|---|---|
| `PROMPT_STUDIO_LISTEN` | 业务 HTTP 监听地址 | `127.0.0.1:18081` |
| `PROMPT_STUDIO_ADMIN_LISTEN` | 管理端口（独占 `/metrics`），仅内部监控采集 | `127.0.0.1:18082` |
| `PROMPT_STUDIO_DATABASE_URL` | PostgreSQL DSN | 必填 |
| `PROMPT_STUDIO_TENANT_ENDPOINT` | `forge-tenant-api` 内网地址 | 必填 |
| `PROMPT_STUDIO_TENANT_SERVICE_API_KEY` | Prompt Studio 在 Forge 注册的服务凭据（`ftk_...`） | 必填 |
| `PROMPT_STUDIO_ARTIFACT_ENDPOINT` | `artifact-go` 内网地址 | 必填 |
| `PROMPT_STUDIO_ARTIFACT_SERVICE_API_KEY` | Prompt Studio 调用 `artifact-go` 透传使用的服务凭据（`ftk_...`） | 必填 |

## 快速启动

```bash
docker compose -f deploy/docker-compose.yml up --build
```

健康检查：
- 业务口就绪：`GET http://127.0.0.1:18081/readyz`
- 监控指标（仅管理口暴露，业务口返回 404）：`GET http://127.0.0.1:18082/metrics`

## 四方真服务端到端冒烟

当同工作区存在 `forge-tenant-api`、`artifact-go`、`agentic-kit-api` 时，可直接运行真实四服务联调脚本（自动拉起临时 PostgreSQL 17 与 Redis 7.2 并在退出时清理）：

```bash
bash scripts/e2e-four-services.sh
```
