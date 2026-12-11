# Prompt Studio

面向 Agent 与模型调用业务的 Prompt 管理、调试回放与发布平台。基于 `server-go` + PostgreSQL + `forge-tenant-api` + `artifact-go` 构建，与 `agentic-kit-api` / `agentic-kit-worker` 配合使用，并通过轻量无状态 SDK 服务非 Agent 的直接模型调用业务。

> **当前状态**：架构与 M1 接口设计已定稿（已对照底座源码完成两轮跨模型独立架构审查并全部修订完成），尚未开始业务代码实现。

## 核心定位与边界

- **版本与存储交给 `artifact-go`（零代码改动、内网隔离）**：`prompt`、`prompt-snippet`（复用片段）和 `eval-dataset`（测试集）的版本、草稿与单目标环境别名（`staging` / `preview` / `production`）全部存放在 `artifact-go`，本仓库不存第二份正文；`artifact-go` 仅在集群内网可达，`AllowedPropagationServices` 仅放行 `prompt-studio` 与 `agentic-kit-api`，非 Agent SDK 通过 Prompt Studio 只读解析接口读取。
- **执行冻结与灰度交给 `agentic-kit-api`**：`AgentConfig.Prompt`（`PromptSpec`）统一支持内联文本或引用 `prompt` 资产，提交 Run 时一次性解析并冻结结果；Agent 百分比灰度做在 `agentic-kit-api` 的 `Agent` 发布层，按完整 `AgentVersion` 做会话级粘性分流；`agentic-kit-worker` M1/M2 不改业务逻辑，仅同步升级 `agentic-kit-api` 依赖并配套发布。
- **规则统一、零 Redis 运维依赖**：`mustache-strict/v1` 渲染、受限 JSON Schema 校验、RFC 8785 摘要和切换前兼容检查抽为仓内独立零依赖 Go 子模块 `pkg/promptspec/go.mod`；全程仅依赖 PostgreSQL 与 `artifact-go` 原生 `requestKey` 做幂等，不引入 Redis；切换环境别名采用“先写带租约的本地状态再执行、超时反查核对”机制并支持人工解除 `unknown`。
- **不自建 Trace 表与样本池表**：监控复用有界 Prometheus 指标、OTel 与 `agentic-kit-api` 的运行统计查询；样本清洗、审核与版本化归 Dataset / 独立评测模块（短期直接用 `artifact-go` `eval-dataset` 原生草稿与版本），本仓库只维护 **4 张核心业务表**。

## 文档入口

| 文档 | 说明 |
| :--- | :--- |
| [docs/architecture.md](docs/architecture.md) | 顶层架构、底座接口对齐与分阶段技术设计方案 |
| [CONTEXT.md](CONTEXT.md) | 领域术语表（统一 Prompt、Snippet、Alias、Playground、Session Replay 等称谓） |
| [doc/openapi/m1.yaml](doc/openapi/m1.yaml) | Prompt Studio M1 OpenAPI 3.1 接口定义 |
| [docs/m1-agentic-kit-api-spec.md](docs/m1-agentic-kit-api-spec.md) | `agentic-kit-api` 与 `agentic-kit-worker` M1 逐文件改动清单与验收矩阵 |
