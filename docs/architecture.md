# Prompt Studio 技术设计方案

> **设计前提与核验说明**：本方案基于 Forge 新底座（`server-go` + `forge-tenant-api` + `artifact-go` + `agentic-kit-api` / `agentic-kit-worker` + 独立通用评测模块 + OpenTelemetry）从零设计，不兼容老 `prism` / `agentic-kit` v2.x，也不为历史版本保留冗余字段。所有跨仓库接口与行为均已对照同工作区内真实源码核验，并已吸收两轮跨模型独立审查的全部修订。

---

## 1. 整体架构与四层职责边界

将**版本存储**、**Prompt 管理与实验**、**Agent 执行与灰度**、**评测数据集**拆分到各自最合适的一层，避免职责重叠和重复造轮子：

| 层级 | 组件 | 核心职责 | 明确不做 |
| :--- | :--- | :--- | :--- |
| **版本存储** | `artifact-go`（**零代码改动**） | 存放不可变版本（`prompt` / `prompt-snippet` / `eval-dataset`）、草稿（`Drafts`）和单目标环境别名（`Aliases`） | 不存灰度权重、不做流量分流 |
| **Prompt 管理服务** | **Prompt Studio** | `prompt` / `prompt-snippet` 业务写入口、片段编译展开、发版与切换别名时的强制校验、兼容检查预览、Playground / Session Replay 对比调试、环境别名切换与回滚、非 Agent SDK 只读解析代理、一键联动 Agent 灰度 | 不参与 Agent 推理运行期、不自建 Trace/Span 表、不自建样本审核池表、不造重型审批流引擎 |
| **执行与灰度内核** | `agentic-kit-api` + `worker` | 提交 Run 时单次解析并冻结 Prompt、**原生 `AgentVersion` 级会话粘性灰度**、`Session Fork` + `LayerFS` 分叉回放、`/internal/v1/goals` 自动迭代、用量统计接口；`worker` 同步升级依赖保证子任务透传与恢复一致 | 不包含 Prompt 工作台与评测编排逻辑 |
| **非 Agent 业务 / 数据集模块** | 轻量无状态 SDK / 独立评测模块 | SDK 通过 Prompt Studio 只读解析接口拉取 Prompt，叠加本地 SWR 缓存、磁盘快照与冷启动代码 `Fallback`；样本清洗、审核与数据集版本化归独立评测/Dataset 模块（短期直接用 `artifact-go` `eval-dataset` 原生草稿与版本） | — |

### 4 条核心边界与残余风险说明

1. **坚持 `artifact-go` 零代码改动的部署隔离策略**：
   - 因 `artifact-go` 的写接口路径不带资产类型，且仅对 `agent-memory` 硬编码了写方限制，因此采用**网络与服务白名单隔离**：
     - `artifact-go` 仅在集群内网可达，**不对外暴露用户入口**（外部用户持 `ftk_` 或会话 Cookie 无法访问 `artifact-go`）；
     - `artifact-go` 的 `AllowedPropagationServices` 配置仅放行 **`prompt-studio`**（部署清单必填项）和 **`agentic-kit-api`**；
     - 非 Agent 业务 SDK 不直连 `artifact-go`，统一走 Prompt Studio 提供的只读解析接口。
   - **明确记录的残余风险**：`agentic-kit-api` 与 `prompt-studio` 同在 `AllowedPropagationServices` 白名单内，理论上具备调用 `artifact-go` 写接口的通道权限；工程上通过代码规范约定 `agentic-kit-api` 对 `prompt` 类型仅调用只读 `Resolve`。
2. **线上高可用与应急降级**：
   - **Agent 场景**：`agentic-kit-api` 和 `agentic-kit-worker` 运行期直读内网 `artifact-go`，**完全不依赖 Prompt Studio 存活**；对不可变 `/versions/...` 走进程内永久 LRU 缓存，对别名支持可选短 TTL 的出错应急缓存（`stale-if-error`；无缓存冷启动且 `artifact-go` 不可达时才会失败）。
   - **非 Agent SDK 场景**：SDK 通过 Prompt Studio 只读解析接口拉取，采用本地内存 SWR 缓存 + 磁盘快照 + 代码显式 `WithFallback(...)`，Prompt Studio 短暂宕机时已预热服务和配置了 `Fallback` 的新实例均不受影响。
3. **数据只存一份，不重复存储**：不可变正文、草稿、别名全在 `artifact-go`；运行事件、工具轨迹和费用明细全在 `agentic-kit-api` 与 OTel 后端；样本集在 `eval-dataset` / 独立评测模块；Prompt Studio 本地 PostgreSQL 只维护 **4 张核心业务表**。
4. **Agent 灰度按整包版本走**：Agent 灰度永远以完整的 `AgentVersion`（Prompt + 模型 + 工具 + Skills）为单位在 `agentic-kit-api` 执行；日常纯文案微调则走 `aliases/production` 切换 + 兼容检查 + 快速回滚。

---

## 2. 系统全景与协作关系

```mermaid
flowchart TB
    subgraph Users["使用方与入口"]
        StudioUI["Prompt Studio 工作台"]
        App["场景应用（Coding / Writing / 业务后端）"]
        ThinSDK["轻量无状态 SDK（Go / Python，非 Agent 直调）"]
    end

    subgraph Studio["Prompt Studio（Prompt 业务写入口 & 非 Agent 只读解析代理）"]
        AssetMgr["资产目录与编译展开\n(prompt + prompt-snippet + pkg/promptspec)"]
        Lab["调试与回放\nPlayground（多版本×多模型对比）\nSession Replay（Session Fork 真实回放）"]
        Release["发布与联动\n(静态校验 / 兼容预览 / 带租约状态审计 /\nAlias 切换回滚 / 联动 Agent 灰度)"]
        StudioDB[(PostgreSQL\n仅 4 张核心业务表)]
    end

    subgraph CoreInfra["Forge 共享基础设施（内网隔离）"]
        Tenant["forge-tenant-api\n（用户/ftk_/服务认证 + RBAC）"]
        Artifact["artifact-go（零代码改动，仅内网可达）\nAllowedPropagationServices: prompt-studio, agentic-kit-api\n（prompt / prompt-snippet / eval-dataset + Drafts + Aliases）"]
    end

    subgraph AgentCore["agentic-kit-api + worker（执行与灰度内核）"]
        AgentAPI["agentic-kit-api\nAgentConfig.Prompt 单次 Resolve + 冻结快照\nAgentVersion 级会话粘性灰度\nSession Fork + promptOverride + toolGuardMode\n/internal/v1/goals + RunTrace + 统计查询"]
        AgentWorker["agentic-kit-worker\n同步升级 agentic-kit-api 依赖\n消费冻结快照并透传子任务 PromptManifest"]
    end

    subgraph EvalAndObs["评测模块 & 统一观测"]
        EvalSys["独立通用 Agent 评测 / Dataset 模块\n（短期直读 artifact-go eval-dataset）"]
        OTel["OTel Collector + Prometheus / Grafana"]
    end

    StudioUI & App --> Studio
    ThinSDK -->|只读解析 + 本地 SWR 缓存 & Fallback| Studio
    Studio --> Tenant & StudioDB
    Studio -->|内网服务透传：Draft / 编译发布 / Alias CAS| Artifact
    Studio -->|按用户权限联动创建候选 AgentVersion & 调灰度| AgentAPI
    Lab -->|单轮矩阵| ModelEP["OpenAI 兼容推理端点"]
    Lab -->|Session Fork + 内部执行| AgentAPI
    Studio -.->|RunTrace 一键导出失败样例| EvalSys
    EvalSys -.->|服务白名单回写评测摘要| Studio

    App -->|提交 Run| AgentAPI
    AgentAPI -->|提交期事务外只读 Resolve & 冻结| Artifact
    AgentAPI --> AgentWorker --> ModelEP
    AgentAPI & ThinSDK -.->|OTLP + 有界 Prometheus 指标| OTel
    AgentAPI -.->|受控只读 SQL 统计 / RunTrace| Studio
    OTel -.->|SDK 侧指标查询| Studio
```

---

## 3. 核心数据模型：Prompt + Snippet（内联引用 + 编译期展开）

已核验 `artifact-go` 真实约束（**对 `artifact-go` 零代码改动**）：
- 支持任意符合 `^[a-z][a-z0-9_-]{0,63}$` 的自定义类型（仅保留 `agent-memory`）；
- 原生支持 `VersionScheme = "integer"`、`Protected = true`、内联 JSON `Version.Payload <= 256 KiB`、多草稿 CAS（`expectedRevision`）与单目标 `Alias` CAS（`expectedRevision`）；
- **关键核验约束**：
  1. `CreateVersion` **不允许同时传 `draftID` 和 `payload`**（`artifact-go/internal/app/version/fingerprint.go:40-42`）；
  2. `Artifact.Name` 会先转小写再校验匹配 `^[a-z][a-z0-9_-]{0,127}$`（不支持大写与 `.`）；
  3. `Resolve` 要求调用方作用域（`TenantID` + `ProjectID`）与 URI 严格一致，且内置虚拟别名 `latest` 会自动解析到最新可用版本；
  4. 无 `ListAliases` 接口；`GetAlias` 在别名未创建时返回 `404 AliasNotFound`（新建时 `expectedRevision = 0`）；
  5. 归档（`ArchiveArtifact`）**不可逆**，归档后建草稿和发版返回 `409 ArtifactArchived`，不解除 `Protected`，已发布版本和已有 `Alias` 仍可读；
  6. `table.Draft` 无创建人字段。

在 `artifact-go` 上定义 **2 类指令资产**（外加评测集 `eval-dataset`），均使用 `VersionScheme = "integer"`、`Protected = true`：

| `artifact-go` Type | 定位 | 复用范围 | 关键规则 |
| :--- | :--- | :--- | :--- |
| **`prompt-snippet`** | 可复用的纯静态公共段落（安全规范、输出格式、代码审查清单） | 项目级共享（M1）；租户级跨项目共享（`ProjectID=nil`，M2） | 不能单独上线；纯静态文本、禁止嵌套；仅允许被同项目（M2 含同租户共享）引用，禁止跨项目引用 |
| **`prompt`** | 可独立验证、发布与挂载的正式 Prompt | 项目级共享（支持多人 Draft 编辑） | 正文用 `{{> 局部名}}` 引用固定版本片段 + 强类型 `variablesSchema` + 编译期静态展开 `compiledTemplate` / `compiledMessages` |

### 3.1 `prompt-snippet` 不可变载荷（`prompt-snippet/v1`）

```json
{
  "schemaVersion": "prompt-snippet/v1",
  "category": "guardrail",
  "content": "你必须严格遵守企业安全规范，严禁泄露任何密钥、内网拓扑、客户手机号或身份证号。",
  "commitMessage": "补充禁止泄露客户手机号与身份证号条款",
  "contentDigest": "sha256:..."
}
```

### 3.2 `prompt` 不可变载荷（`prompt/v1`，≤ 256 KiB）

#### 类型 A：`promptType = "text"`（供 `agentic-kit-api` 使用）

> `agentic-kit-api` 只消费纯系统提示词文本，不支持角色化 `fewShot` 列表，因此 `text` 类型不设 `fewShot` 字段，且**禁止传入 `outputSchema`**（传入返回 `400`）。`recommendedModel` 仅作为 Playground 与直调参考，**对 `agentic-kit-api` 的 Agent 不生效**（Agent 模型参数以 `AgentConfig.Model` 为准）。

```json
{
  "schemaVersion": "prompt/v1",
  "promptType": "text",
  "templateSyntax": "mustache-strict/v1",
  "snippets": {
    "security_rules": {
      "artifactURI": "artifact://t_acme/artifacts/prompt-snippet/art_sec/versions/ver_001",
      "contentDigest": "sha256:..."
    },
    "output_format": {
      "artifactURI": "artifact://t_acme/projects/p_coding/artifacts/prompt-snippet/art_fmt/versions/ver_003",
      "contentDigest": "sha256:..."
    }
  },
  "body": {
    "template": "{{> security_rules}}\n\n你是 {{repo_name}} 项目的研发助手，目标语言为 {{language}}。\n{{extra_rules}}\n\n## 输出规范\n{{> output_format}}"
  },
  "variablesSchema": {
    "type": "object",
    "required": ["repo_name", "language"],
    "additionalProperties": false,
    "properties": {
      "repo_name": { "type": "string", "minLength": 1, "maxLength": 128 },
      "language": { "type": "string", "enum": ["go", "python", "typescript"] },
      "extra_rules": { "type": "string", "default": "" }
    }
  },
  "compiledTemplate": "你必须严格遵守企业安全规范，严禁泄露任何密钥、内网拓扑、客户手机号或身份证号。\n\n你是 {{repo_name}} 项目的研发助手，目标语言为 {{language}}。\n{{extra_rules}}\n\n## 输出规范\n所有变更必须先给出修改文件清单，再给代码 diff。",
  "commitMessage": "引入安全规范 v1 与代码输出规范 v3",
  "contentDigest": "sha256:...",
  "recommendedModel": {
    "temperature": 0.2,
    "maxTokens": 4096
  }
}
```

#### 类型 B：`promptType = "chat"`（供非 Agent 轻量直调 SDK 使用）

- `body.messages` 为结构化消息模板数组，每条消息的 `template` 支持 `{{> 局部名}}` 片段引用与 `{{变量}}` 占位，且支持具名历史消息插槽（`placeholder`，显式声明 `required: true|false`）；
- 可选附带 **`outputSchema`**（JSON Schema，供分类、抽取等直调业务绑定模型 `response_format` 结构化输出，**不放 `Tools` 定义**）：
  ```json
  "body": {
    "messages": [
      { "role": "system", "template": "{{> security_rules}}\n\n你是 {{product}} 的客服助手。" },
      { "role": "placeholder", "name": "conversation_history", "required": false },
      { "role": "user", "template": "用户等级：{{tier}}\n问题：{{question}}" }
    ]
  },
  "outputSchema": {
    "type": "object",
    "required": ["intent", "reply"],
    "properties": {
      "intent": { "type": "string", "enum": ["billing", "technical", "other"] },
      "reply": { "type": "string" }
    }
  }
  ```
- 发布时同步生成展开后的只读 `compiledMessages` 数组；SDK 渲染输出标准 `[]ChatMessage` 供业务直接发给推理网关。

> **`contentDigest` 覆盖范围**：按 RFC 8785 规范化 JSON 计算 SHA-256。`prompt-snippet/v1` 覆盖 `{category, content}`；`prompt/v1` 覆盖 `{promptType, compiledTemplate/compiledMessages, variablesSchema, outputSchema}`，**不包含 `commitMessage`**，用于准确比对实际内容是否变化。

### 3.3 共享核心包 `pkg/promptspec`、语法规则与发布流程

1. **仓内独立零依赖子模块 `pkg/promptspec/go.mod`（彻底避免跨仓循环依赖）**：
   - 将 `mustache-strict/v1` 词法与渲染、手写受限 JSON Schema 子集校验（不向 `agentic-kit-api` 引入第三方 `jsonschema` 依赖）、RFC 8785 规范化 JSON 与摘要、以及切换前兼容检查抽成 `prompt-studio` 仓内独立零依赖 Go 子模块 **`pkg/promptspec/go.mod`**（`module github.com/FlyTOmeLight/prompt-studio/pkg/promptspec`，零第三方依赖，独立打 tag 如 `pkg/promptspec/v0.1.0`）；
   - Prompt Studio 主服务、`agentic-kit-api` 与 `sdk/go/promptv1` 直接引用该子模块（不会因为 M2/M3 `prompt-studio` 依赖 `agentic-kit-api` 而形成 Go 模块循环依赖）；同时提供跨语言 Golden 测试向量，供 Python SDK 对齐。
2. **内联片段引用（`{{> alias}}`）的 5 条硬规则**：
   - **语法**：变量占位符匹配 `{{\s*[A-Za-z_][A-Za-z0-9_]{0,63}\s*}}`；片段引用匹配 `{{>\s*[A-Za-z_][A-Za-z0-9_]{0,63}\s*}}`。
   - **跨项目隔离**：M1 中 `snippets[alias].artifactURI` **仅允许指向同项目的项目级片段**（M2 开启租户级共享后允许同租户共享片段），引用其他项目的片段直接返回 `400 SnippetReferenceInvalid`。
   - **发布锁不可变版本**：`snippets[alias].artifactURI` 必须是不可变 `/versions/...` URI（禁止绑别名），且目标 `snippet` 处于 `ready` 且未归档（已有历史版本不受后续归档影响）。
   - **禁止嵌套与隐式变量**：`prompt-snippet` 严禁包含 `{{> ...}}` 与 `{{变量}}`（纯静态、最多展开 1 层）；编译时原样内联片段正文，不做反转义。
   - **双向核对**：编译时校验正文中每个 `{{> alias}}` 都在 `snippets` 中声明，且没有多余的未引用声明。
3. **`mustache-strict/v1` 渲染规范**：
   - **仅 `\{{` 是转义**：单遍扫描器将 `\{{` 输出为字面 `{{`；**其他所有反斜杠一律原样保留**（绝不改坏正文里的正则 `\\d`、Windows 路径或 JSON 转义示例）。
   - **严格词法边界**：`{{{` 或未闭合 `{{` 在发版时直接返回 `400 InvalidPromptSyntax`；独立出现的 `}}` 按普通文本处理；变量值中的 `{{other}}` 原样输出、永不二次解析（防止模板语法注入，但不等同于防御模型层的提示词注入）。
   - **类型与序列化**：`variablesSchema` 限定支持可执行子集（`type`、`required`、`properties`、`additionalProperties`、`default`、`enum`、`const`、`minLength`/`maxLength`、`minimum`/`maximum`、`minItems`/`maxItems`、`items`）；每个 `default` 值本身必须合法；运行时只接受 `string`、`integer`、`number`、`boolean` 与 `array of string`（数字按 JSON 字面量输出，`array of string` 按 `\n` 拼接）；模板引用的变量合并 `Defaults` 与 Schema `default` 后仍缺失或为 `null` 时返回 `400`。
4. **资产创建命名与两库一致性**：
   - 用户的展示名（允许大小写与 `.`）只存本地 `prompt_assets.name`，用 `LOWER(name)` 部分唯一索引保证大小写不敏感唯一；
   - 调用 `artifact-go` `CreateArtifact` 时，直接用本地生成的全小写资产 ID（如 `ast_01jq...`，天然符合 `^[a-z][a-z0-9_-]{0,127}$`）作为 `artifact-go` 的 `Name`；
   - 创建顺序：先以 `hash(actorID, path, idempotencyKey)` 为 `requestKey` 调 `artifact-go` `CreateArtifact`，成功后再写本地 `prompt_assets`（对 `artifact_id` 建唯一索引），确保重试结果一致、不留孤儿记录。
5. **草稿编辑与两步编译发布流**：
   - **从已有版本创建草稿**：由 Prompt Studio 读取该版本中的源码字段（`body` / `snippets` / `variablesSchema` / `outputSchema` / `recommendedModel`）后调 `CreateDraft(payload)` 创建草稿，**不使用 `artifact-go` 原生 `SourceVersionID`**（避免把 `compiledTemplate`、`contentDigest` 等发布期字段拷回草稿）。草稿创建人信息存入草稿 `annotations.createdBy`。
   - **发布流程**（`POST .../versions`）：
     1. 按 `(draftID, expectedDraftRevision)` 读取草稿并核对修订号（不一致返回 `409`）；
     2. 在内存执行 `pkg/promptspec` 静态校验、校验所有引用片段属于同租户共享或同项目（读租户级片段先验租户 `AccessRead`，再构造全新共享身份 `RequestIdentity{TenantID, ProjectID: nil, ResourceUserID: nil}` 调 `Resolve`），展开生成完整不可变载荷；
     3. 用绑定操作键与编译输入的固定 `requestKey` 调用 `artifact-go` `CreateVersion`（**传 `payload`、不传 `draftID`**，`Protected: true`）；
     4. 远端成功后，在**一个本地 PostgreSQL 事务**里幂等写入 `prompt_dependencies` 并按 `sequence` 单调更新 `prompt_assets.latest_version = GREATEST(latest_version, sequence)`；同时支持在查询版本列表/依赖或周期任务中按 `artifact-go` 版本列表补齐因进程崩溃遗漏的本地依赖与 `latest_version`；
     5. 若 `deleteDraftAfterPublish == true`，最后以原 `expectedDraftRevision` 调用 `DeleteDraft`；若期间有并发新编辑返回 `409`，保留新草稿且不回滚已发布版本（返回 `draftRetained: true`）。
6. **归档与依赖查询规则**：
   - 归档不可逆，归档后新建草稿和发版返回 `409 ArtifactArchived`；对 `snippet` 仅阻止新版本再引用，历史版本仍可读；对 `prompt` 已有 `production` 别名继续生效供存量读取，不再允许新建草稿或发新版本。
   - `GET .../dependents` 返回顶层拆分为 **`activeItems`**（当前活跃别名指向的版本正在引用，反映线上真实受影响范围）与 **`historicalItems`**（仅历史版本引用），条目内列出 `aliases`；当前别名指向优先从本地最近一条 `succeeded` 审计推算（避免 `3N` 次 `GetAlias` 风暴）；查租户级 `snippet` 时，对每个宿主项目逐项校验调用方 `AccessRead` 并裁剪无权项目条目。

---

## 4. 与 `agentic-kit-api` 的协同：冻结、Agent 级灰度与真实回放

### 4.1 统一配置字段与提交期冻结：`PromptSpec` 与 `PromptManifest`（M1）

沿用 `agentic-kit-api` 现有 `Skills` 的“事务外解析 + 事务内冻结”模式（见同工作区 `agentic-kit-api/internal/app/execution/{skills,submission}.go`），**不新增 Prompt 表**：

1. **`AgentConfig` 统一为单字段 `Prompt`**（`pkg/agent/types.go`，取代旧 `SystemPrompt`）：
   ```go
   type PromptSpec struct {
       // Inline 与 ArtifactURI 二选一互斥（validate.go 强校验）：
       Inline      string         `json:"inline,omitempty"`      // 简单/测试 Agent 直接内联纯文本系统提示词
       ArtifactURI string         `json:"artifactURI,omitempty"` // 引用 artifact-go 项目级 prompt：仅允许 /versions/{id} 或 /aliases/{staging|preview|production}，禁止 aliases/latest
       Defaults    map[string]any `json:"defaults,omitempty"`    // 仅 ArtifactURI 模式可用：Agent 级静态默认变量
   }

   type AgentConfig struct {
       // ... 既有字段（Model / Tools / MCPServers / Skills / SubAgents 等）...
       Prompt PromptSpec `json:"prompt"`
   }
   ```
   - **发布期前置校验**：在 `agentic-kit-api/internal/app/agent/service.go` 执行 `PublishAgent` 时，额外校验 `Prompt.ArtifactURI` 属于当前 Agent 所属项目（空项目直接拒绝）、并试解析一次确认 `promptType == "text"`，把配置错误提前拦在发布期。
2. **Run 提交入参、多轮变量与子 Agent 变量规则**：
   - `SendMessageRequest`（`POST /v1/sessions/{id}/messages`）与 `ExecutionSpec`（`POST /internal/v1/executions`）均新增可选字段：
     - `PromptVariables map[string]any`（主 Agent 运行时变量）；
     - `SubAgentPromptVariables map[string]map[string]any`（可选，**按 `SubAgentSpec.Name` 做键**覆盖专职子 Agent 变量，因同一 `AgentID` 可按不同 `Name` 挂多次；不传则子 Agent 只用自身 `Prompt.Defaults`）。
   - **多轮 Chat 规则**：`SubmitChat` **逐轮显式传 `PromptVariables`**（不隐式沿用上一轮）；合并后仍缺必填变量直接返回 `400`。
   - `chatRequestHash` 与 `applicationRequestHash` 对**原始请求输入**（含 `PromptVariables`、`SubAgentPromptVariables` 和原始 `AgentVersion`）规范化算 SHA-256，并在任何远端请求前先走 `s.replay`。
3. **提交期事务外单次解析、权限隔离缓存与冻结**：
   - **Step 0**：先走 `s.replay`，命中直接返回原 Run。
   - **Step 1 — 安全缓存与作用域校验**：先校验请求具备当前非空 `(tenantID, projectID)` 的项目读权限，且 `ArtifactURI` 属于同一 `(tenantID, projectID)`（子 Agent 的 `prompt` 亦须与当前会话同项目）。若为不可变 `/versions/...`，以 **`(tenantID, projectID, versionURI)` 为键**查进程内永久 LRU 缓存；未命中或指向固定环境别名时，以项目共享身份（`withScopeIdentity(..., shared=true)`）单次调用 `artifact-go` `Resolve`（别名可选配短 TTL `stale-if-error` 应急缓存），校验 `Artifact.Type == "prompt"`、`Version.State == "ready"`、`Payload.PromptType == "text"`。
   - **Step 2**：调用共享包 `pkg/promptspec` 合并变量、校验 Schema 并渲染产出最终系统提示词（失败直接 `400`，不进 DB 事务、不占幂等键）。
   - **Step 3 — 冻结进 `Spec`、`ContextSnapshot` 与 `durable_run`**：
     - 渲染后的最终文本经 `SubmissionFacts.SystemInstruction` 写入 `Spec.SystemPrompt` → 由现有 `freezeContextMaterials` 写入 `FrozenMaterials.SystemInstruction`；
     - 5 个不可变来源字段写入 `Spec.PromptManifest`（落入 `table.ExecutionSnapshot`，字段顺序和类型与 `execution.Spec` 严格一致以支持 Go 直接类型转换）：
       ```go
       type PromptManifest struct {
           ArtifactID      string   `json:"artifactID"`                // artifact-go 里的 prompt 资产 ID（用于按资产统计）
           VersionURI      string   `json:"versionURI"`                // 本次提交实际解析并冻结的不可变版本地址
           Version         string   `json:"version"`                   // 冻结的版本号字符串（如 "12"，对齐 artifact-go VersionIdentity.Version）
           SnippetURIs     []string `json:"snippetURIs,omitempty"`     // 编译期展开引用的全部不可变 snippet 版本地址
           VariablesDigest string   `json:"variablesDigest,omitempty"` // 合并校验后最终变量的 RFC 8785 SHA-256 摘要（仅用于判断变量是否一致）
       }
       ```
     - 同时在 `durable_run` 上记录 `RoutingBucket`（`primary` / `canary` / `direct`），确保统计准确。
4. **子 Agent 透传与 `agentic-kit-worker` 配套发布**：
   - `freezeSubAgents`（专职子 Agent）各自解析冻结 `PromptManifest` 写入 `SubAgentSnapshot`；`pkg/durable/subtask.go` 派生专职子 Run 时复制 `SubAgentSnapshot.PromptManifest`，动态委派（`selfDelegate`）继承父 Run 的 `SystemPrompt` 与 `PromptManifest`。
   - **配套发布要求**：因 `agentic-kit-worker` 直接依赖 `agentic-kit-api` 模块，M1/M2 不改 `worker` 业务代码，但**必须同步升级 `agentic-kit-worker` 的 `agentic-kit-api` 依赖并重新发布**。

### 4.2 Agent 级粘性灰度发布（M2，归属 `agentic-kit-api`）

1. **版本计数器与线上指针解耦**：
   - `table.Agent` 新增自增版本计数器 `LatestVersion int`（与线上指针 `PublishedVersion` 解耦）、`CanaryVersion *int`、`CanaryWeight int`（`0..100`，默认 `0`）、`RolloutRevision int64`（CAS 防并发修改覆盖）；
   - `table.AgentSession` 新增 `PinnedAgentVersion int`（所有新会话必写）与 `RoutingBucket string`（`"primary"` / `"canary"`）；
   - `goal_iteration.go` 与 `subtask.go` 新建子/续跑 Run 时同步复制 `RoutingBucket`；
   - 通过 `POST /v1/agents/:id/canary-versions`（或整合进 `PUT /v1/agents/:id/rollout`）基于当前不可变 `PublishedVersion` 克隆配置（不覆盖未发布 Draft），并将线上主版本与灰度候选版本中涉及的浮动别名 `Prompt.ArtifactURI` 统一锁定为不可变 `/versions/...` URI；仍在灰度或被活跃会话引用的 `AgentVersion` 禁止删除。
2. **会话粘性、回滚生效范围与 `Session Fork` 规则**：
   - **Chat 模式**：`POST /v1/sessions` 创建任何新会话时，在事务内原子选定版本并写入 `PinnedAgentVersion` 与 `RoutingBucket`（`CanaryWeight == 0` 时固定写 `PublishedVersion` / `"primary"`；`CanaryWeight > 0` 时按 `fnv64a(sessionID) % 100 < uint64(CanaryWeight)` 分桶）。
   - **回滚生效范围**：将 `CanaryWeight` 归零（`rollback`）**立即阻断所有新会话进入灰度**；已绑定到候选版本的存量会话默认保持同一会话内版本不变直到结束（如需强制迁移存量灰度会话，显式传 `forceMigrateActiveSessions=true` 并记审计）。
   - **`Session Fork`**：分叉会话时复制源会话/切点对应的 `PinnedAgentVersion`。
3. **Application 自动路由（`agentVersion = 0`）防并发竞态**：
   - 允许 `ExecutionSpec.AgentVersion = 0` 表示走 Agent 发布态自动路由；`applicationRequestHash` 对原始输入（含 `0`）计算并先走 `s.replay`；
   - 提交前先派生 `sessionID` 并预加载配置；进入 DB 事务锁住 `agent_session` 行后原子确认或写入 `PinnedAgentVersion`——若并发调权导致锁内版本与预加载版本不一致，释放事务按锁内版本重读一次再提交；显式 `agentVersion > 0` 与既有 `PinnedAgentVersion` 冲突返回 `409 Conflict`。
4. **跨服务权限边界（尊重 `agentic-kit-api` 现有 `owner` 模型）**：`agentic-kit-api` 当前的 `Agent` 与 `Session` 按个人 `owner_id` 隔离，本方案**不顺手大改执行内核权限模型**——M2 联动 Agent 灰度与 M3 会话回放均透传当前用户真实身份，仅允许该 Agent/Session 的 `owner` 本人（或对应应用服务账号）操作，由 `agentic-kit-api` 逐端点校验租户、项目、操作者与所有权。

### 4.3 Session Replay：基于 `Session Fork` 的真实回放与只读保护（M3）

在 `agentic-kit-api` 内部执行接口 `POST /internal/v1/executions`（`ExecutionSpec`）上新增两项**仅对分叉会话生效**的字段：
1. **`PromptOverride *PromptSpec`**（可选，仅 `session.ParentSessionID != ""` 允许）：替换本次回放 Run 使用的 Prompt，走完整校验、渲染与 `PromptManifest` 冻结流程，不改动生产 `AgentID` 版本号。
2. **`ToolGuardMode string`**（`""` / `"normal"` / `"read_only_only"`，仅分叉会话可启用）：
   - 冻结进 `Spec` 并由专职子 Agent、动态委派子 Run 与崩溃恢复全程继承；
   - 开启 `read_only_only` 时，工具执行前强制检查：**默认禁用全部外部 HTTP / MCP 工具**（不论其配置声明的 `Policy` 为何），返回结构化拦截结果并记入 `RunTrace`；仅放行隔离 LayerFS 沙箱内的内置只读工具，以及经过平台审核、绑定只读凭据或模拟端点的白名单工具。
3. **回放变量输入**：`POST .../replays/fork` 要求调用方显式传入经授权的重放 `promptVariables`（及可选按子 Agent `Name` 映射的 `subAgentPromptVariables`），并经 `agentic-kit-api` 校验当前用户对源会话的读权限。

### 4.4 自动调优：基于 `/internal/v1/goals` 的 Prompt Improver（M3）

明确完整 4 步编排顺序：
1. `POST /v1/sessions` 创建隔离优化会话；
2. `POST /internal/v1/goals` 创建 `Goal`（设硬预算与 `StallMark` 3 次停滞熔断）；
3. 显式调用 `POST /internal/v1/executions`（带同一 `sessionID`、`goalID` 与幂等键）启动首轮执行；
4. 每轮完成后由 Prompt Studio 跑指定测试集并写回 `POST /internal/v1/goals/{id}/evaluations` 驱动下一轮迭代（支持人工中途 `Steer`）；
5. 给 Prompt Improver 的工具凭据仅限写目标 `prompt` 的 `Draft` 与 `EvalRun`，无权发版、切环境别名或改线上 Agent 灰度。

---

## 5. 发布机制：确定性强制校验 + 带租约状态审计 + 可视化评测

```text
1. 编辑 Draft (artifact-go, CAS)
   ↓ [强制校验 1：模板语法 / snippet 同租户或同项目锁版且未归档 / 变量 Schema / 密钥扫描]
2. 编译展开并发布不可变版本 prompt@v13（CreateVersion(payload) → 本地单事务写依赖与 latest_version → 按原修订删草稿）
   ↓ [按需对比验证：Playground / Golden Set / Session Replay / 外部评测 → 挂成 v13 的 EvalRun 记录]
3. 两种上线方式（二选一）：
   ├─ 方式 A（直接切换别名）：预览兼容检查 → Promote aliases/production → v13（或 Rollback 回指旧版）
   │     [强制校验 2：切换前兼容检查] + RBAC 校验
   │     + 本地写带 lease_until 的 pending 审计（串行锁）→ CAS PutAlias → 更新终态（租约过期后用 GetAlias 核对）
   └─ 方式 B（受控灰度）：联动 agentic-kit-api 克隆不可变生产版本创建候选 AgentVersion（锁 v13）
         → 10% → 50% → 100% 会话粘性灰度（CanaryWeight 归零即刻阻断新流量）
```

### 5.1 两道确定性强制校验与兼容预览接口

1. **发版校验（Draft → 不可变版本，毫秒级）**：
   - `mustache-strict/v1` 词法合法、变量与 `variablesSchema` 双向核对（含所有 `default` 值合法性）、`text` 禁止 `outputSchema`、`{{> snippet}}` 均指向同项目（M2 含同租户共享）的 `ready` 且未归档不可变 `/versions/...` 且无嵌套；
   - **高置信密钥硬拦截**：内置零外部依赖的高置信凭据正则（PEM 私钥块、`ftk_`、`sk-`、`AKIA`、常见 Bearer 密钥模式），不做易误伤示例文本的宽泛中文 PII 拦截；
   - **长度上限**：展开后正文 ≤ **128 KiB**（且整体载荷 ≤ `artifact-go` 256 KiB 上限），不引入分词器依赖。
2. **切换前兼容检查（`production` 的 `promote` 与 `rollback` 均执行，毫秒级）**：
   - 提供只读预览接口 **`POST .../aliases/{alias}/compatibility`**，供发布确认页在用户点击确认前展示 `{compatible, breakingChanges[], warnings[]}`（其中 `warnings` 包含 `outputSchema` 变更提示）；`409 SchemaIncompatible` 错误体通过 `details` 返回同样明细。
   - **以下情形一律判为不兼容变更并默认拦截**：
     1. 改变 `promptType`；
     2. 新增必填变量，或**新增可选变量但模板正文直接引用且没有 `default` 值**；
     3. 删除已有字段（当 `additionalProperties: false` 时会导致老调用方报 `400`）、修改字段类型、收紧枚举/长度/数值范围；
     4. `chat` 新增 `required: true` 的 `placeholder` 或删除已声明 `placeholder`；
     5. 出现超出可执行子集、无法静态判断兼容性的 Schema。
   - 遇不兼容变更时默认拦截（提示走方式 B 灰度升级）；紧急确认同步发版或回滚（例如新版加了字段后紧急回滚到旧版）时，由 `manage` 权限显式传 `force=true` + 非空 `reason` 放行并记审计。

### 5.2 带租约的状态审计与异常核对（消除并发误判与永久锁死）

所有 `promote` / `rollback` 严格执行带租约的 4 步状态流转：
1. **权限、兼容与读现状**：先验权与做切换前兼容检查，调 `GetAlias(includeDeleted=true)`；**若返回 `404 AliasNotFound`，视为 `from_alias_revision = 0`、无当前目标版本**；
2. **本地写带租约的 `pending` 审计 + 串行锁**：在本地 PG 事务内插入 `prompt_release_audits`（`status = "pending"`、`lease_until = now() + 30s`，`request_key = hash(actorID, path, idempotencyKey)`）。部分唯一索引 `WHERE status IN ('pending', 'unknown')` 保证同一 `(asset_id, alias)` 严格串行；
3. **调远端 CAS**：调用 `artifact-go` `PutAlias(alias, toVersionID, expectedRevision = from_alias_revision)`，**客户端请求超时必须严格小于租约时长**（如 `15s < 30s`，大于 `artifact-go` 内部重试窗口上限并留余量）；
4. **更新终态与过期核对**：
   - `PutAlias` 明确成功 → 条件更新 `WHERE id = ? AND status = 'pending'` 置为 `succeeded` 及 `to_alias_revision`；
   - `PutAlias` 明确返回 4xx 业务拒绝 → 条件更新置为 `failed`；
   - **仅当 `pending` 的租约已过期（`lease_until < now()`）**（避免误判其他副本仍在执行中的重试）或当前请求明确收到超时/`OperationOutcomeUnknown` 且超时后触发核对（遇冲突请求顺带核对 + 后台周期扫描任务），调用 `GetAlias(includeDeleted=true)` 反查：
     - 远端 `revision == from_alias_revision + 1` 且 `target == to_version` → 条件置为 `succeeded`；
     - 远端 `revision == from_alias_revision` 且 `target == from_version` → 条件置为 `failed`；
     - 观测到非预期修订号 → 条件置为 `unknown` 并告警。
   - **`unknown` 人工关闭出口**：提供仅 `manage` 权限可用的 `POST .../prompts/:id/audits/:auditID/resolve`，人工核实 `artifact-go` 真实状态后显式更新为 `succeeded` 或 `failed`（必填 `reason`），解除锁死。

### 5.3 评测记录与权限规则

- 任意不可变版本可挂载多条 `prompt_eval_runs` 记录（`golden_set` / `session_replay` / 外部 `agent_eval`），确认页展示版本 Diff + 兼容预览结果 + 最新评测摘要。
- 直接复用 `forge-tenant-api` RBAC：`staging` / `preview` 需项目 `write`；`production` 默认 `write`（开启 `prod_require_admin` 或 `force=true` 需 `manage`；`rollback` 必填 `reason`，`promote` 仅 `force=true` 时必填 `reason`；`prod_require_eval` 在 M1 禁开，M2 开放）。

---

## 6. 观测统计与数据集边界（不自建 Trace/Span 表与样本表）

1. **Trace / Span 属性**（写入 `agentic-kit-api` `durable.submit` Span、`RunTrace` 及非 Agent SDK OTel 拦截器）：`prompt.id`、`prompt.version_uri`、`prompt.version_number`、`agent.version`、`agent.routing_bucket`。
2. **Prometheus 严格控制标签基数**：严禁把无上限增长的 `agent_id`、`prompt_id`、`version_uri` 放进 Prometheus label；仅用有界枚举维度（`status`、`routing_bucket`、`mode`）做平台级告警。
3. **按资产/版本/灰度桶精确对比查询（`GET .../prompts/:id/metrics`）**：Agent 场景走 `agentic-kit-api` 带租户/项目硬过滤的只读 SQL 统计接口 `GET /internal/v1/metrics/prompts`（按 `artifactID` + `version` + `agent_version` + `routing_bucket` 统计成功率、耗时分位、`tokens_used` 与 `cost_usd`）；非 Agent SDK 场景走统一 OTel 后端查询。
4. **数据集边界**：Prompt Studio 不自建样本审核池表；样本清洗审核与版本化归独立评测/Dataset 模块（短期直接用 `artifact-go` `eval-dataset` 原生 `Draft` → `Version`），Prompt Studio 仅提供监控/回放详情页一键导出失败样例入口，以及按不可变 `datasetURI` 读取测试集。

---

## 7. 本地数据模型（仅 4 张核心业务表）

Prompt Studio 独占 PostgreSQL Schema，遵循 `FlyTOmeLight/server-go`（`v0.19.2+`，Go `1.27+`）规范：
- 数据库驱动使用 `_ "github.com/FlyTOmeLight/server-go/db/postgres"`；
- 建表初始化沿用 `agentic-kit-api/internal/schema/init.go` 约定：事务内加 `pg_advisory_xact_lock` + GORM `AutoMigrate` + 幂等 `CREATE UNIQUE INDEX IF NOT EXISTS`，**不维护版本化 SQL 迁移脚本**；
- 时间列统一 `timestamptz`，JSON 列统一 `jsonb`，索引以 `tenant_id` 前导；所有 SQL 查询显式过滤 `tenant_id`（及 `project_id`）。

| 表名 | 职责 | 关键字段、索引与约束 |
| :--- | :--- | :--- |
| **`prompt_assets`** | 目录索引与保护开关 | `id`, `tenant_id`, `project_id`（`NULL`=租户级 `snippet`）, `kind` (`snippet`/`prompt`), `prompt_type`, `name`, `description`, `artifact_id`（唯一索引）, `latest_version`, `prod_require_admin` (`bool`, default `false`), `prod_require_eval` (`bool`, default `false`, M1 禁开), `labels_json`, `archived_at`, `created_at`, `updated_at`；部分唯一索引分别约束租户级 `(tenant_id, kind, LOWER(name)) WHERE project_id IS NULL` 与项目级 `(tenant_id, project_id, kind, LOWER(name)) WHERE project_id IS NOT NULL` |
| **`prompt_dependencies`** | 片段反向依赖索引 | `tenant_id`, `prompt_asset_id`, `prompt_version`, `snippet_asset_id`, `snippet_alias`, `snippet_version_uri`, `created_at`；唯一键 `(tenant_id, prompt_asset_id, prompt_version, snippet_alias)`；索引 `(tenant_id, snippet_asset_id)` |
| **`prompt_eval_runs`** | 版本评测对比记录 | `id`, `tenant_id`, `project_id`, `asset_id`, `version_number`, `version_uri`, `baseline_version_uri`, `dataset_uri`, `source` (`golden_set`/`session_replay`/`agent_eval`), `status` (`running`/`passed`/`failed`/`error`/`insufficient_evidence`), `summary_json`, `report_uri`, `created_by`, `created_at`, `finished_at` |
| **`prompt_release_audits`** | 带租约的发布状态与不可变审计 | `id`, `tenant_id`, `project_id`, `asset_id`, `alias`, `action` (`promote`/`rollback`/`agent_canary_start`/`agent_canary_adjust`/`agent_canary_promote`/`agent_canary_rollback`), `status` (`pending`/`succeeded`/`failed`/`unknown`), `lease_until`, `from_version`, `from_alias_revision`, `to_version`, `to_alias_revision`, `target_agent_id`, `canary_weight`, `force`, `reason`, `eval_run_id`, `actor_id`, `request_key`（存 `hash(actorID, path, idempotencyKey)`）, `request_fingerprint`, `created_at`, `resolved_at`；唯一约束 `(tenant_id, project_id, request_key)`；部分唯一索引 `(asset_id, alias) WHERE status IN ('pending', 'unknown')` 串行化未决操作 |

---

## 8. 接口总览：分作用域 HTTP API 与轻量 SDK

### 8.1 路由分组与鉴权、错误及幂等约定

- **鉴权与错误统一**：Prompt Studio 在外层薄包装 `forge-tenant-api` 鉴权错误，将全站错误统一为扁平结构 `{code, message, requestId, details?}`，同时原样保留上游精确错误码（如 `ACCESS_DENIED`、`SCOPE_REQUIRED`、`INVALID_SCOPE`、`SCOPE_NOT_FOUND`、`AMBIGUOUS_IDENTITY_PROOF`）。
- **幂等机制（不引入 Redis）**：Prompt Studio **不依赖 Redis**，不挂载 `server-go` `idempotence/redisstore`；所有变更接口在应用层强制校验 `Idempotency-Key` 非空：
  - 创建资产、草稿编辑、发版、归档统一派生稳定 `requestKey = hash(actorID, path, idempotencyKey)` 透传给 `artifact-go` 原生幂等；
  - `promote` / `rollback` / `resolve audit` 由本地 PostgreSQL `prompt_release_audits` 唯一索引 `(tenant_id, project_id, request_key)` 提供持久化幂等。
- `RunMode="release"` 开启 `AdminListen` 隔离 `/metrics` 与 `pprof`。

#### A. 租户级共享片段路由组（`RequireTenant: true`，全部 `[M2]`）
> M1 表结构（`prompt_assets.project_id` 可空与双部分唯一索引）已预留支持，零返工；路由与跨项目依赖裁剪在 M2 开启。
- `POST /v1/tenants/:tid/snippets`（`TenantAction: AccessWrite`，仅租户 `admin`）
- `GET /v1/tenants/:tid/snippets`、`GET /v1/tenants/:tid/snippets/:id`、`PATCH /v1/tenants/:tid/snippets/:id`
- `POST/GET/PUT/DELETE /v1/tenants/:tid/snippets/:id/drafts[/:draftID]`（`AccessWrite`/`AccessRead`）
- `POST/GET /v1/tenants/:tid/snippets/:id/versions[/:number]`（`AccessWrite`/`AccessRead`）
- `GET /v1/tenants/:tid/snippets/:id/dependents`（`AccessRead`，按调用方宿主项目权限逐项裁剪，区分 `activeItems` 与 `historicalItems`）
- `POST /v1/tenants/:tid/snippets/:id/archive`（`TenantAction: AccessManage`）

#### B. 项目级资产、调试与发布路由组（前缀 `/v1/tenants/:tid/projects/:pid`，`Action: AccessRead | AccessWrite | AccessManage`）
- **项目级片段与 Prompt `[M1]`**：
  - `POST/GET .../prompts`（`kind=snippet|prompt`）、`GET/PATCH .../prompts/:id`、`POST .../prompts/:id/archive`（`AccessManage`）
  - `POST/GET/PUT/DELETE .../prompts/:id/drafts[/:draftID]`（`AccessWrite`/`AccessRead`）
  - `POST/GET .../prompts/:id/versions[/:number]`（`AccessWrite`/`AccessRead`；执行 3.3 两步编译发布流）
  - `GET .../prompts/:id/dependents`（`AccessRead`）
  - `POST .../prompts/:id/render`（`AccessRead`，纯渲染 + Schema 校验预览）
  - `POST .../prompts/:id/resolve`（`AccessRead`，供非 Agent SDK 只读解析固定版本或 `staging`/`preview`/`production` 环境别名）
- **环境别名切换、兼容预览、回滚与审计 `[M1]`**：
  - `GET .../prompts/:id/aliases`（`AccessRead`，查 `staging` / `preview` / `production` 当前指向）
  - `POST .../prompts/:id/aliases/:alias/compatibility`（`AccessRead`，确认页只读兼容预览，返回 `compatible`、`breakingChanges`、`warnings`）
  - `POST .../prompts/:id/aliases/:alias/promote` 与 `POST .../prompts/:id/aliases/:alias/rollback`（共用权限、兼容检查与带租约状态审计）
  - `GET .../prompts/:id/audits`（`AccessRead`）
  - `POST .../prompts/:id/audits/:auditID/resolve`（`AccessManage`，人工核实后关闭 `unknown` 审计）
- **调试、回放、评测、灰度联动与监控 `[M2 / M3]`**：
  - `[M2]` `POST .../playground/run`、`POST .../prompts/:id/versions/:number/evals/golden`、`GET .../prompts/:id/versions/:number/evals`
  - `[M2]` `POST .../prompts/:id/agent-rollout`、`GET .../prompts/:id/metrics`
  - `[M3]` `POST .../replays/fork`、`POST .../improver/runs`

#### C. 内部服务评测结果回写路由 `[M3]`（`MiddlewareServiceAuth` + `ServiceAllowlist` + 资产范围校验）
- `POST /internal/v1/tenants/:tid/projects/:pid/prompts/:assetID/versions/:number/evals`

### 8.2 轻量无状态 SDK（Go SDK `[M1]`，Python SDK / 磁盘快照 / Webhook 失效 `[M2]`）

```go
// Go SDK（sdk/go/promptv1，M1 随后端同步交付：/resolve + 内存 SWR 缓存 + WithFallback + Render + OTel）
p, err := client.Resolve(ctx, promptsdk.ResolveRef{
    TenantID: "t_acme", ProjectID: "p_kefu", AssetID: "ast_kefu", Alias: "production",
}, promptsdk.WithFallback(fallbackChatPrompt)) // 冷启动断网时 100% 应急可用
// 内部策略：
// 1) [M1] 环境别名采用内存 Stale-While-Revalidate（默认 TTL 60s：过期立即返回旧缓存 + 后台异步刷新，不拖慢接口响应）；
// 2) [M1] 不可变版本按 (tenantID, projectID, versionURI) 键控永久内存缓存；
// 3) [M2] 补充本地磁盘快照持久化、Python SDK，以及订阅发布 Webhook 实现缓存主动失效。
messages, err := p.RenderChat(
    map[string]any{"product": "Acme", "tier": "vip", "question": userText},
    promptsdk.WithPlaceholder("conversation_history", historyMsgs),
)
// 如 Prompt 定义了 outputSchema，可通过 p.OutputSchema() 传给模型 response_format
promptotel.AnnotateSpan(ctx, p.Manifest())
```

---

## 9. 分阶段实施蓝图与跨仓增量清单

| 阶段 | 核心目标 | 跨仓精确增量 | 关键里程碑验收 |
| :--- | :--- | :--- | :--- |
| **M1：双线资产底座 + `pkg/promptspec` 子模块 + 极薄 Go SDK + `agentic-kit-api` 冻结** | 同时打通 **Agent 线（`text`）** 与 **非 Agent 线（`chat` + `outputSchema` + `/resolve` + 极薄 Go SDK `sdk/go/promptv1`）**；聚焦项目级 `prompt` 与项目级 `snippet`（表结构预留租户级可空，不引 Redis）；落地高置信密钥硬拦截 + 128 KiB 长度上限 + 兼容预览 + 带租约状态审计与 `unknown` 人工关闭；**同步在 `agentic-kit-api` 将 `AgentConfig.Prompt` 统一为 `PromptSpec` 并落地发布期前置校验、提交期冻结与 `PromptManifest`；同步升级 `agentic-kit-worker` 依赖并配套发布**；前端工作台独立并行推进 | 1. 新建 `prompt-studio`（独立子模块 `pkg/promptspec/go.mod` + `server-go` 骨架 + `schema.Init` + M1 项目级 API + 极薄 Go SDK `sdk/go/promptv1`）<br>2. `agentic-kit-api` 完整改动见 [docs/m1-agentic-kit-api-spec.md](m1-agentic-kit-api-spec.md)<br>3. `agentic-kit-worker` 升级 `agentic-kit-api` 依赖并配套发布（零业务逻辑改动）<br>4. `artifact-go` **零代码改动**（内网隔离 + `AllowedPropagationServices` 配置） | 外部用户凭据无法访问内网 `artifact-go`；项目级 `snippet` 内联进 `prompt` 编译发布且禁止跨项目引用；高置信密钥与超长正文被拦截；并发改草稿不被误删；`aliases/latest` 被拒绝；`promote`/`rollback` 预览与拦截准确，租约过期后核对不误判且 `unknown` 可人工关闭；`agentic-kit-api`（含子 Agent 与崩溃恢复）`Spec.SystemPrompt` 非空且 100% 锁定 `PromptManifest`；非 Agent Go 业务通过 `sdk/go/promptv1` 完成 SWR 缓存、Fallback 与 `chat` 渲染 |
| **M2：租户级共享片段 + `AgentVersion` 级原生灰度 + Playground + Golden Set + 统计 + Webhook / Python SDK** | 开启租户级跨项目共享 `snippet`（路由组 A + 跨项目 `dependents` 权限裁剪）；在 `agentic-kit-api` 落地原生 `Agent` 级会话粘性灰度（尊重现有 `owner` 模型；`LatestVersion` 解耦 + `RolloutRevision` CAS + `agent_session.pinned_agent_version` + `durable_run.routing_bucket` + 子任务/续跑复制 + `agentVersion=0` 自动路由）与有界 Prometheus 指标 + 受控只读 SQL 统计接口；在 Prompt Studio 落地联动灰度、Playground、Golden Set（开放 `prod_require_eval`）、签名 Webhook、Go SDK 磁盘快照持久化与 Python SDK | 1. `agentic-kit-api` 补 `Agent` / `AgentSession` / `durable_run` 灰度与分组字段、`PUT /v1/agents/:id/rollout`、有界指标与 `GET /internal/v1/metrics/prompts`<br>2. `agentic-kit-worker` 随依赖升级配套发布<br>3. `prompt-studio` 租户级 `snippets` + 联动灰度 + Playground + Golden Set + 发布 Webhook + Go 磁盘缓存 & Python SDK<br>4. `artifact-go` 仍**零代码改动** | 租户级安全片段跨项目引用且 `dependents` 按项目裁剪权限；Agent `owner` 一键发起 10% → 50% → 100% 粘性灰度，候选基于不可变生产版本克隆且双方锁定 Prompt 版本；Chat 多轮不跳版、`weight=0` 即刻阻断新流量、Application `agentVersion=0` 同键重试不 409；切换别名触发签名 Webhook；按版本/灰度桶统计成本与错误率准确 |
| **M3：Session Replay + 通用评测挂接 + Prompt Improver + Prompt-as-Code CLI** | 落地基于 `Session Fork` 的 Session Replay 真实多轮对比（默认禁用全部外部 HTTP/MCP 工具且子任务继承）；打通外部评测/Dataset 模块的失败样例导出与结果回写；落地 4 步编排的 Prompt Improver `Goal`；提供 `prompt-cli pull/push` 支持 Git 双向同步 | 1. `agentic-kit-api` 内部执行接口针对 forked session 新增 `promptOverride` 与 `toolGuardMode=read_only_only`；`agentic-kit-worker` 补工具执行前只读拦截与子任务继承<br>2. `prompt-studio` Session Replay + 外部评测/Dataset 联动 + Prompt Improver 编排 + `prompt-cli` | 线上失败 Session 一键分叉对比新旧 Prompt 轨迹与 USD 成本，默认阻断全部外部 HTTP/MCP 工具且子 Run 继承只读保护；Prompt Improver 完整触发首轮并按评测回执续跑，凭据仅限写 Draft；支持通过 CLI 双向同步 Git 与 Prompt Studio |

---

## 10. M1 接口与改动文档及下一步

M1 的详细接口与改动文档已就绪：
1. **Prompt Studio M1 HTTP 接口定义**：[doc/openapi/m1.yaml](../doc/openapi/m1.yaml)
2. **`agentic-kit-api` 与 `agentic-kit-worker` M1 改动细则**：[docs/m1-agentic-kit-api-spec.md](m1-agentic-kit-api-spec.md)
3. **下一步开发起点**：先实现仓内独立零依赖子模块 `pkg/promptspec/go.mod`，并同步搭建 `prompt-studio` 的 `server-go` 项目骨架、4 张表 `schema.Init` 与极薄 Go SDK `sdk/go/promptv1`。
