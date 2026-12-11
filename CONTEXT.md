# Prompt Studio 领域术语

本文件统一 Prompt Studio 的资产、片段复用、调试回放、发布环境与灰度协同称谓，对齐业界主流产品（Anthropic Console / Langfuse / LangSmith / PromptLayer / Braintrust）的通行表达，描述 [docs/architecture.md](docs/architecture.md) 的目标语义。

## Prompt 资产与复用

**Prompt**：存放在 `artifact-go`（`type="prompt"`）的正式提示词，包含正文模板、可选的片段引用表（`snippets`）、输入变量 Schema、可选输出结构 `outputSchema`（仅 `chat` 类型可用）、推荐模型参数，以及发布时展开好的只读模板（`compiledTemplate` / `compiledMessages`）。

**复用片段（Snippet）**：存放在 `artifact-go`（`type="prompt-snippet"`）的纯静态公共段落（如安全规范、输出格式、代码审查清单）。M1 先支持项目级共享，M2 扩展支持租户级跨项目共享（`ProjectID=nil`）。`Snippet` 不能单独上线，只能被同项目（M2 含同租户共享）的 `Prompt` 用 `{{> 局部名}}` 引用（禁止跨项目引用、禁止嵌套）；归档不可逆，只禁止新版本再引用，不影响已有历史版本读取。

**Prompt 类型（PromptType）**：区分 `Prompt` 结构形态的不可变声明，对齐业界通行的 `text` / `chat` 两类：
- `text`：单段系统提示词模板，供 `agentic-kit-api` 使用（不含多轮历史占位符、不含 `fewShot`、不允许设置 `outputSchema`）；
- `chat`：多角色消息列表（`system` / `user` / `assistant` + 可选具名 `placeholder`），供非 Agent 直调业务使用，可附带 `outputSchema` 约束结构化输出。

**输入变量（Variables / VariablesSchema）**：`Prompt` 中 `{{var_name}}` 占位符的受限 JSON Schema 子集定义，在发版和提交 Run 时校验必填项、类型与取值范围；切换或回滚 `production` 环境时须通过切换前兼容检查（`chat` 类型同时检查 `placeholder`）。

**编译后模板（CompiledTemplate / CompiledMessages）**：发布 `Prompt` 新版本时，将正文中所有 `{{> 局部名}}` 引用的固定版本 `Snippet` 原位替换为真实文字后的只读模板（仅保留运行时 `{{变量}}`）。渲染时按词法切分做单遍替换、不再二次解析（仅 `\{{` 转义为字面 `{{`，其余反斜杠原样保留；防止模板语法注入，但不等同于防御模型层的提示词注入）。

**草稿（Draft）**：尚未发布的源码编辑副本，直接存放在 `artifact-go` 的 `Drafts` 里，用修订号（`expectedRevision`）防并发覆盖；发布时由 Prompt Studio 读取指定修订号完成编译展开，再作为完整不可变载荷发布。

**发布环境（Alias）**：界面与日常沟通中称发布环境，固定集合为 **`staging`、`preview`、`production`**（刻意不用 `canary` 命名，避免与 Agent 灰度发布混淆；禁止绑定 `artifact-go` 内置虚拟别名 `latest`），底层直接映射 `artifact-go` 的单目标 `Alias`。

## 与 `agentic-kit-api` 执行与灰度协同

**Prompt 引用配置（PromptSpec）**：`agentic-kit-api` 中 `AgentConfig.Prompt` 的统一字段，二选一：`Inline`（简单场景直接写纯文本）或 `ArtifactURI + Defaults`（引用 `artifact-go` 的 `prompt` 固定版本或 `staging`/`preview`/`production` 环境别名，并可配默认变量）。

**Prompt 快照（PromptManifest）**：Run 提交时冻结在 `durable_run.spec` 里的 5 个不可变来源字段：`ArtifactID`（资产 ID）、`VersionURI`（不可变版本地址）、`Version`（版本号如 `"12"`）、`SnippetURIs`（引用的片段版本列表）与 `VariablesDigest`（变量摘要，仅用于判断两次提交的变量是否一致）。

**Agent 级灰度发布（Agent Canary Rollout）**：建在 `agentic-kit-api` 的 `Agent` 发布层的百分比灰度能力（自增版本计数器 `LatestVersion` + 线上主版本 `PublishedVersion` + 候选版本 `CanaryVersion` + 权重 `CanaryWeight 0..100` + 修订号 `RolloutRevision` 防并发覆盖）。所有新会话创建时都写入固定版本 `PinnedAgentVersion` 和分组 `RoutingBucket`（并同步记入每次 `durable_run`），保证同一会话内多轮一致，且 Prompt、模型、工具和 Skills 作为完整 `AgentVersion` 一起灰度。

**回放只读保护（ToolGuardMode）**：`agentic-kit-api` 内部执行接口仅对分叉会话（`Session Fork`）开放的副作用开关（`normal` / `read_only_only`）。开启 `read_only_only` 时默认禁用全部外部 HTTP/MCP 工具（仅放行经审核且配只读凭据或模拟端点的白名单工具），并由子任务和崩溃恢复全程继承。

## 调试、回放与评测

**Playground（对比调试台）**：面向单轮模板和 `chat` 类型的多版本 × 多模型并排交互调试台。

**会话回放（Session Replay）**：基于 `agentic-kit-api` 的 `Session Fork`、`LayerFS` 检查点以及分叉会话专属的 `promptOverride` + `toolGuardMode=read_only_only`，从线上真实会话分叉多条隔离分支，对比候选 Prompt 的工具调用轨迹、上下文裁剪和 USD 成本。

**Prompt 优化器（Prompt Improver）**：运行在 `agentic-kit-api` 内部 `Goal`（`/internal/v1/goals`）上的受控自动调优任务，按“建会话 → 建 Goal → 显式发首轮 → 回写评测续跑”的顺序在预算和停滞检测（`StallMark`）限制下读取失败轨迹并产出待审 `Draft` 与对比评测报告；其凭据仅限写草稿和评测记录，无权发版或改线上环境。

**评测记录（EvalRun）**：挂在某个不可变 `Prompt` 版本上的对比评测摘要与报告链接（来源可为内置 `golden_set`、`session_replay` 或独立评测模块 `agent_eval`），用于发布前辅助人工判断。

**发布审计（ReleaseAudit）**：保存在本地 PostgreSQL 的发布状态与审计记录（`pending` / `succeeded` / `failed` / `unknown`，带租约 `lease_until`），用于串行化同一资产同一环境的变更、在租约过期后通过 `GetAlias` 核对最终结果，支持 `manage` 权限人工关闭 `unknown`，并留存 `promote`、`rollback` 及联动 Agent 灰度的完整记录。
