# `agentic-kit-api` 与 `agentic-kit-worker` M1 工程改动细则

本文档是 [docs/architecture.md](architecture.md)（M1 阶段）面向 `agentic-kit-api` 与 `agentic-kit-worker` 仓库的逐文件实现说明。所有文件路径与现有符号均已对照当前工作区代码核验；项目尚未投产，**无需兼容旧 `AgentVersion` 的 `SystemPrompt` 字段**。

---

## 1. M1 改动边界总览

- **`agentic-kit-api`**：
  1. `AgentConfig` 统一改为单字段 `Prompt PromptSpec`（取代旧 `SystemPrompt`），只接受 `/versions/{verID}` 或 `/aliases/{staging|preview|production}`，**显式禁止 `aliases/latest`**；
  2. 在 `PublishAgent` 时前置校验 `Prompt.ArtifactURI` 归属当前项目（空项目拒绝）并试解析确认 `promptType == "text"`；
  3. `SendMessageRequest` 与 `ExecutionSpec` 新增 `PromptVariables` 与 `SubAgentPromptVariables`（**按 `SubAgentSpec.Name` 做键**），纳入原始输入 `requestHash`；
  4. 引入仓内独立零依赖子模块 `github.com/FlyTOmeLight/prompt-studio/pkg/promptspec`（位于 `prompt-studio/pkg/promptspec/go.mod`，独立打 tag，彻底避免与 `prompt-studio` 根模块循环依赖，统一 `mustache-strict/v1` 渲染、手写受限 JSON Schema 校验与 RFC 8785 摘要，**不新增 `jsonschema/v6` 第三方依赖**），在 DB 事务外解析 `prompt`（含按 `(tenantID, projectID, versionURI)` 隔离的永久 LRU 缓存，以及别名可选短 TTL `stale-if-error` 应急缓存），通过 `SubmissionFacts` 冻结进 `Spec.SystemPrompt` + `Spec.PromptManifest`；
  5. `durable.submit` OTel Span 补充 `prompt.id`、`prompt.version_uri`、`prompt.version_number`；`durable_run` 预留 `RoutingBucket` 列（M1 固定写 `"direct"`）；
  6. **不新增数据库表**，沿用 `internal/schema/init.go` 现有 `AutoMigrate` 初始化。
- **`agentic-kit-worker`**：
  - M1 **不改业务逻辑代码**，但因其 `go.mod` 直接依赖 `github.com/FlyTOmeLight/agentic-kit-api`（内嵌 `pkg/durable`），**必须同步升级 `agentic-kit-api` 模块版本并配套发布**。
- **`artifact-go`**：**零代码改动**（仅部署层隔离在内网，并将 `prompt-studio` 加入 `AllowedPropagationServices`）。

---

## 2. `agentic-kit-api` 逐文件改动清单

### 2.1 `pkg/agent/types.go` & `pkg/agent/validate.go`

- **`pkg/agent/types.go`**（当前 `AgentConfig` 在 L151-162）：
  - 新增 `PromptSpec`（配置态：“去哪找指令 + 默认变量”）：
    ```go
    type PromptSpec struct {
        Inline      string         `json:"inline,omitempty"`      // 方式 1：直接内联纯文本系统提示词（简单/测试 Agent 用）
        ArtifactURI string         `json:"artifactURI,omitempty"` // 方式 2：引用 artifact-go 项目级 prompt 资产 URI
        Defaults    map[string]any `json:"defaults,omitempty"`    // 仅 ArtifactURI 模式可用：Agent 级静态默认变量
    }
    ```
    | 字段 | 含义与用途 | 约束 |
    | :--- | :--- | :--- |
    | `Inline` | 直接写在 `AgentConfig` 里的纯文本系统提示词，适用于测试或极简 Agent | 与 `ArtifactURI` 严格互斥；启用时 `Defaults` 必须为空，Run 提交不接受 `PromptVariables` |
    | `ArtifactURI` | 指向 `artifact-go` 项目级 `prompt` 资产的 URI | 与 `Inline` 严格互斥；仅允许 `/artifacts/prompt/{id}/versions/{verID}` 或 `/artifacts/prompt/{id}/aliases/{staging\|preview\|production}`，**显式拒绝 `aliases/latest`** 及租户级/非 `prompt` URI |
    | `Defaults` | 该 Agent 绑定的静态默认变量 | 仅 `ArtifactURI` 模式可用；优先级：`Schema default < Defaults < 请求级 PromptVariables` |
  - 将 `AgentConfig.SystemPrompt string` 替换为 `Prompt PromptSpec`（JSON tag `"prompt"`），提供 `ClonePromptSpec`。
- **`pkg/agent/validate.go`**：
  - `ValidateAgentConfig` 强校验上述 `config.Prompt` 规则；`Defaults` 仅允许标量（`string`/`number`/`bool`）与 `[]string`。

### 2.2 `internal/app/agent/service.go`（发布期前置校验）

- 在 `PublishAgent`（L200+）与草稿保存校验流程中：
  - 若 `config.Prompt.ArtifactURI != ""`：校验 `identity.ProjectID != nil && *identity.ProjectID != ""`（空项目返回 `agent.ErrInvalid`），校验 URI 中的 `(tenantID, projectID)` 等于当前 Agent 所属项目，并试调用一次 `ResolvePrompt` 确认资产存在、状态 `ready` 且 `promptType == "text"`，避免错误配置留到运行时才报 400。

### 2.3 `pkg/execution/types.go` & `pkg/execution/snapshot.go`

- **`pkg/execution/types.go`**：
  - 新增 `PromptManifest`（5 个最小不可变字段，对齐 `artifact-go` 命名）：
    ```go
    type PromptManifest struct {
        ArtifactID      string   `json:"artifactID"`
        VersionURI      string   `json:"versionURI"`
        Version         string   `json:"version"`
        SnippetURIs     []string `json:"snippetURIs,omitempty"`
        VariablesDigest string   `json:"variablesDigest,omitempty"`
    }
    ```
    | 字段 | 含义与用途 | 示例 |
    | :--- | :--- | :--- |
    | `ArtifactID` | `artifact-go` 中该 `prompt` 资产的 ID，用于 OTel 标注及按资产 SQL 等值过滤统计 | `"art_01JQ..."` |
    | `VersionURI` | 提交期实际解析并冻结的**不可变**版本 URI（直接用于 `artifact-go` `Resolve` 查原文，崩溃恢复永远锁定） | `"artifact://t_acme/projects/p_coding/artifacts/prompt/art_1/versions/ver_012"` |
    | `Version` | 冻结的版本号字符串，直接对齐 `artifact-go` `VersionIdentity.Version`（用于看板分组对比与排障） | `"12"` |
    | `SnippetURIs` | 编译期展开引用的全部不可变 `prompt-snippet` 版本 URI（按 key 字典序稳定排列，用于引用追溯） | `["artifact://t_acme/artifacts/prompt-snippet/art_sec/versions/ver_001"]` |
    | `VariablesDigest` | 合并校验后最终变量的 RFC 8785 规范化 JSON SHA-256 摘要（仅用于判断两次提交变量是否一致） | `"sha256:4e0740..."` |
  - `Spec`（L109-132）：保留 `SystemPrompt string`（渲染冻结后的纯文本），新增 `PromptManifest *PromptManifest`（`json:"promptManifest,omitempty"`）。
  - `SubAgentSnapshot`（L147-162）：保留 `SystemPrompt string`，新增 `PromptManifest *PromptManifest`（`json:"promptManifest,omitempty"`）。
  - `ExecutionSpec`（L359-374）：新增：
    - `PromptVariables map[string]any`（`json:"promptVariables,omitempty"`）
    - `SubAgentPromptVariables map[string]map[string]any`（`json:"subAgentPromptVariables,omitempty"`，**key 为 `SubAgentSpec.Name`**）
  - `SubmitCommand` 与 `SubmissionFacts`：新增 `SystemInstruction string` 与 `PromptManifest *PromptManifest`。
- **`pkg/execution/snapshot.go`**：
  - 新增 `ClonePromptManifest(m *PromptManifest) *PromptManifest`（深拷贝 `SnippetURIs`）；
  - `CompileRunSpec`（L13-39）：新增显式参数 `systemPrompt string` 与 `promptManifest *PromptManifest`（不再读旧 `config.SystemPrompt`）；
  - `CloneSubAgents`（L49-67）：同步深拷贝 `sub.PromptManifest = ClonePromptManifest(sub.PromptManifest)`。

### 2.4 `internal/table/run.go`

- `ExecutionSnapshot`（L16-39）：新增 `PromptManifest *execution.PromptManifest`（`json:"promptManifest,omitempty"`）。
  - **关键约束**：`pkg/durable/subtask.go:154` 等处使用 Go 结构体直接强转 `table.ExecutionSnapshot(spec)`，因此 `ExecutionSnapshot` 新增字段的位置、名称与类型必须与 `execution.Spec` **逐字完全一致**。
- `Run`（L41+）：新增 `RoutingBucket string`（`gorm:"type:text;not null;default:'direct'"`），M1 固定写 `"direct"`（M2 在 `goal_iteration.go:195` 与 `subtask.go:154` 同步复制）。

### 2.5 HTTP 入口、Service 中间层与 SDK

- **`sdk/go/agenticv1/agentic_api_session.go`**、**`internal/app/session/controller.go`**、**`internal/app/session/service.go`（L112）**：
  - `SendMessageRequest` 新增 `PromptVariables` 与 `SubAgentPromptVariables`（key 为 `SubAgentSpec.Name`）；
  - `controller.go` → `session/service.go` → `execution/submission.go` 逐层逐轮显式传递。
- **`sdk/go/agenticv1/agentic_api_execution.go`** & **`internal/app/run/executions.go`**：透传 `ExecutionSpec.PromptVariables` 与 `ExecutionSpec.SubAgentPromptVariables`。
- **`sdk/go/agenticv1`** Agent DTO：同步更新 `AgentConfig.Prompt`（`PromptSpec`）。

### 2.6 `internal/client/artifact.go`（`ResolvePrompt`）

- 新增 `ResolvePrompt(ctx context.Context, identity Identity, uri string) (*ResolvedPrompt, error)`：
  - 先校验 `identity.ProjectID != nil && *identity.ProjectID != ""`（否则返回 `agent.ErrInvalid`，避免空指针解引用）；
  - **必须调用 `c.withScopeIdentity(ctx, identity, true)`**（`shared = true`，项目共享作用域 `ResourceUserID == nil`）；
  - 校验 `resp.Artifact.Type == "prompt"`、`resp.Version != nil && resp.Version.State == artifactv1.VersionStateReady`、且 `TenantID`/`ProjectID` 与请求一致；
  - 反序列化载荷校验 `schemaVersion == "prompt/v1"`、`promptType == "text"`、`templateSyntax == "mustache-strict/v1"`、`compiledTemplate != ""`；
  - 复用 `mapError`。

### 2.7 `internal/app/execution/prompt.go`（新建，对称于 `skills.go`）

直接调用共享包 **`github.com/FlyTOmeLight/prompt-studio/pkg/promptspec`**，零重复实现：
1. **作用域隔离缓存**：
   - 不可变版本缓存键：`type promptCacheKey struct { TenantID, ProjectID, VersionURI string }`（固定容量如 1024 条，永久 TTL，仅缓存 `/versions/...`）；
   - 别名可选配短 TTL 的出错应急缓存（`stale-if-error`，仅在远端暂时不可达时使用旧值）；
   - **前置授权规则**：无论缓存命中与否，查询缓存前必须已完成当前请求对非空 `(TenantID, ProjectID)` 的 `forge-tenant-api` 项目读权限校验，并核对 URI 的 `(tenantID, projectID)` 与已授权作用域一致。
2. **变量合并、校验、渲染与摘要**：
   - 调用 `promptspec.RenderText(payload, defaults, promptVariables)`：
     - 按 `Schema default < Defaults < PromptVariables` 合并并执行手写受限 JSON Schema 校验；
     - 按 `mustache-strict/v1` 单遍渲染（仅 `\{{` 转义为 `{{`，其余反斜杠原样保留，数字按 JSON 字面量输出，`[]string` 按 `\n` 拼接）；
     - 返回 `(renderedText, manifest, err)`，其中 `manifest.VariablesDigest` 使用 RFC 8785 规范化 JSON 计算 SHA-256，`manifest.SnippetURIs` 按 key 字典序提取；校验失败统一映射为 `agent.ErrInvalid`（400）。

### 2.8 `internal/app/execution/submission.go`

1. **`requestHash` 规范化**（L439-484）：`chatRequestHash` 纳入规范化后的 `PromptVariables` 与 `SubAgentPromptVariables`（空 map 与 `nil` 统一省略；`applicationRequestHash` 自动序列化整个 `ExecutionSpec`），并保持 `s.replay` 在任何远端请求前执行。
2. **主 Agent 事务外冻结**（`SubmitChat` L144-211、`SubmitApplication` L256-318）：
   - `config.Prompt.ArtifactURI != ""`：校验非空项目作用域 + `authorizeProjectArtifactRead`（与 `Skills` 共享 `projectAuthorized`）→ `s.resolvePrompt(...)` 填入 `cmd.SystemInstruction` 与 `cmd.PromptManifest`；
   - `config.Prompt.Inline != ""`：若 `len(promptVariables) > 0` 返回 `agent.ErrInvalid`，否则 `cmd.SystemInstruction = config.Prompt.Inline`、`cmd.PromptManifest = nil`。
3. **专职子 Agent 事务外冻结**（`freezeSubAgents`，L320-395）：
   - 校验请求中 `subAgentPromptVariables` 的每个 key 都存在于 `config.SubAgents` 的 `Name` 集合中（未声明的 key 返回 `agent.ErrInvalid`）；
   - 校验每个带 `Prompt.ArtifactURI` 的子 Agent，其 URI 的 `(tenantID, projectID)` 与当前会话项目一致；
   - 对每个 `sub` 传入 `subAgentPromptVariables[sub.Name]` 调用 `s.resolvePrompt`，并将渲染结果与 `PromptManifest` 传入 `CompileRunSpec`（L376）写入 `SubAgentSnapshot`。

### 2.9 `pkg/durable/submission.go`、`pkg/durable/prepare.go` & `pkg/durable/subtask.go`

- **`pkg/durable/submission.go`**：
  - **关键点（L134-148）**：构造 `execution.SubmissionFacts` 时**必须映射** `SystemInstruction: cmd.SystemInstruction` 与 `PromptManifest: execution.ClonePromptManifest(cmd.PromptManifest)`（遗漏会导致 `Spec.SystemPrompt` 静默为空！）；
  - **`durable.submit` Span（L351-366）**：当 `run != nil && run.Spec.PromptManifest != nil` 时写入 `prompt.id`（`manifest.ArtifactID`）、`prompt.version_uri`（`manifest.VersionURI`）、`prompt.version_number`（`manifest.Version`）。
- **`pkg/durable/prepare.go`**（L49-135）：
  - `PrepareChatSubmission` 与 `PrepareApplicationSubmission` 调用 `execution.CompileRunSpec` 时传入 `facts.SystemInstruction` 与 `facts.PromptManifest`；`freezeContextMaterials`（L591）继续读取 `spec.SystemPrompt`。
- **`pkg/durable/subtask.go`**（`childSpec`，L253-307）：
  - 专职子 Agent 分支显式复制 `PromptManifest: execution.ClonePromptManifest(sub.PromptManifest)`；
  - `selfDelegate` 分支显式深拷贝 `parent.PromptManifest = execution.ClonePromptManifest(parent.PromptManifest)`。

### 2.10 示例、OpenAPI 文档与测试同步

同步更新同仓引用旧 `config.SystemPrompt` 的文件以保证 `go build ./...`、`go vet ./...`、`go test ./...` 全绿：
- `examples/sdk-reference/main.go`（L244, L262）
- `examples/agents/*.json`
- `doc/openapi/Agentic_swagger.{json,yaml}` 与 `docs/api.md`
- 约 20 个涉及 `AgentConfig{SystemPrompt: ...}` 的 `_test.go` 文件

---

## 3. `agentic-kit-worker` 配套升级清单

- **修改文件**：`agentic-kit-worker/go.mod` 与 `go.sum`（升级 `github.com/FlyTOmeLight/agentic-kit-api` 到含 M1 改动的版本）。
- **核验要点**：
  1. `internal/engine/checkpoint.go` 恢复 `durable_run` 时完整保留 `Spec.PromptManifest` 与 `SubAgentSnapshot.PromptManifest`；
  2. worker 派生的专职子 Run 与动态委派子 Run 写入数据库的 `durable_run.spec.promptManifest` 完整一致；
  3. worker 运行期零调用 `artifact-go` `ResolvePrompt`。

---

## 4. M1 验收测试矩阵

| 维度 | 必测用例 | 预期结果 |
| :--- | :--- | :--- |
| **配置与发布校验** | `Inline` 与 `ArtifactURI` 同时空/同时非空、`Inline` 带 `Defaults`、URI 为 `aliases/latest` 或非 `prompt` 类型、发布期绑定 `chat` 类型或跨项目 `prompt` | `ValidateAgentConfig` / `PublishAgent` 直接返回 `ErrInvalid`（400） |
| **变量、转义与渲染** | 缺必填变量、未知字段、枚举越界、变量值含 `{{other}}`、字面 `\{{`、正文含正则 `\\d` 与 Windows 路径、`[]string` 拼接 | 非法输入提交期 400 且不占幂等键；正文 `\\d` 原样保留、变量值 `{{other}}` 不二次展开 |
| **快照非空与冻结** | `ArtifactURI` 模式提交 Run 后检查写入数据库的 `Spec.SystemPrompt` 与 `PromptManifest`；切换别名至 `v2` 后恢复老 Run | `Spec.SystemPrompt` 非空且严格等于渲染文本；老 Run 崩溃恢复 100% 锁定旧版 `VersionURI` |
| **多轮与幂等** | Chat 第 1 轮传必填变量成功、第 2 轮不传；同 `Idempotency-Key` 改 `PromptVariables` 或 `SubAgentPromptVariables`；同键同参重试 | 第 2 轮不传返回 400；同键改参返回 409；同键同参 `s.replay` 直接命中不打 `artifact-go` |
| **缓存与权限隔离** | 同进程不同 `(tenantID, projectID)` 尝试访问另一项目 `versionURI`；合法同项目多次提交同一不可变 `versionURI` | 跨项目直接拒绝（不命中他人缓存）；同项目第 2 次命中 LRU 零远端 RPC |
| **子 Agent（按 Name）与 Worker** | 同一 `AgentID` 以两个不同 `Name` 挂载为子 Agent，分别传不同 `SubAgentPromptVariables`；另测 `selfDelegate` 与 worker 崩溃恢复 | 两个子 Agent 各自渲染对应变量并冻结各自 `PromptManifest`；`selfDelegate` 继承父 `PromptManifest`；worker 恢复不丢字段 |
| **高可用隔离** | 停掉 Prompt Studio 服务，仅保留内网 `artifact-go` 与 `agentic-kit-api` | Agent 新 Run 提交、崩溃接管与重放全部正常 |
