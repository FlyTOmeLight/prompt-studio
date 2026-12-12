# Prompt Studio 工作台

在仓库根运行 `make web` 可按锁文件安装依赖、检查格式并生成 `web/dist/`。开发环境使用 Node.js 24。

```sh
cd web
npm ci
npm run dev
```

开发和预览服务器将 `/v1/` 转发至 `http://127.0.0.1:18081`。可通过环境变量 `PROMPT_STUDIO_API_TARGET` 指向其他可信后端。生产镜像监听 8080，使用 `PROMPT_STUDIO_UPSTREAM` 设置上游地址，默认值为 `http://prompt-studio:18081`。请使用不带路径和末尾斜线的上游地址。

## 使用

- 通过 HTTPS 或 localhost 访问，写请求使用浏览器的 `crypto.randomUUID()`。输入不带 Bearer 前缀的令牌和租户 ID，选择租户共享或指定项目，点击连接。令牌以明文保存在当前站点的 localStorage 中，仅在可信设备使用，离开时可点「清除凭据」。
- 项目可通过片段快速选择器引用同项目或租户共享的最新发布版本。若需固定历史版本，可从片段的版本视图复制 URI。
- 模板使用 `{{name}}` 和 `{{> rules}}`。在 variablesSchema 中声明变量，在片段引用中配置别名与版本 URI。预览使用服务端保存的草稿。「保存并渲染」会先提交修改。发布默认保留草稿。
- 生产环境不兼容时需要管理权限和强制切换原因。回滚也需要原因。遇到结果未知的发布，先核对上游实际切换记录，再处理审计。

## 调试、评测与生产发布

在后端配置 `PROMPT_STUDIO_LLM_BASE_URL`（含模型服务的 API 版本路径，例如 `https://example.org/v1`）、可选的 `PROMPT_STUDIO_LLM_API_KEY` 和 `PROMPT_STUDIO_LLM_DEFAULT_MODEL`。密钥仅由后端读取。可在 `[LLM]` 设置 `AllowedModels`、`MaxConcurrency` 和 `Timeout`。默认不限模型名称，同时最多发起 4 个请求，单次超时 60 秒。同步调试和评测默认允许一小时，外部代理也需要相应的超时配置。

- 「调试当前编辑」可直接测试未保存的模板。「Playground」可并排比较草稿或版本，变量使用 JSON 对象。文本提示可附加一条用户消息，聊天提示可填写消息占位符。
- 「评测」接受 1 到 100 条带唯一 ID 的用例，或指定不可变的 `eval-dataset` 版本 URI，载荷为 `{"cases":[...]}`。选择基线会用相同输入再运行一次。通过率按全部用例计算，默认阈值为 1。推理或渲染错误会阻止通过。全部用例都无法渲染时显示 `insufficient_evidence`。评分使用完整输出，明细保留每例前 8 KiB 的输出预览。请避免发送敏感信息。
- 未配置模型服务或所有推理均失败时，运行接口返回 `503 LLMUnavailable`。局部错误显示在对应的单元格或用例中。评测以幂等键防止重复执行，并发重试可返回 `running`，完成后可刷新历史记录。
- 管理员可在新建或编辑 Prompt 时启用「生产提升需要通过评测」。提升到 production 默认使用该版本最近通过的评测，也可指定评测 ID。无有效证据时返回 `409 EvalGateFailed`，有管理权限的用户可填写原因强制切换。回滚不受此门禁影响。

## 本地端到端测试

需要仓库根 go.mod 指定的 Go 工具链和可运行 PostgreSQL 17 容器的 Docker。

```sh
npx playwright install chromium
npm run test:e2e
```

测试编译 Go 服务和前端，启动临时 PostgreSQL、模拟 Forge Tenant、Artifact Store 和 OpenAI 兼容推理接口 的 HTTP 服务、Vite 预览服务器和无头 Chromium。浏览器验证交互流程，并用同一个客户端直接检查两种 resolve 调用。测试对照 Swagger 统计成功请求。为覆盖未知结果，模拟服务会在 preview 环境丢失写入响应并推进修订号，测试仅在临时数据库中提前到期对应租约，由真实服务完成核对。退出时关闭服务并清理临时数据库容器。
