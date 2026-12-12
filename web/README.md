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

## 本地端到端测试

需要仓库根 go.mod 指定的 Go 工具链和可运行 PostgreSQL 17 容器的 Docker。

```sh
npx playwright install chromium
npm run test:e2e
```

测试编译 Go 服务和前端，启动临时 PostgreSQL、模拟 Forge Tenant 与 Artifact Store 的 HTTP 服务、Vite 预览服务器和无头 Chromium。浏览器验证交互流程，并用同一个客户端直接检查两种 resolve 调用。测试对照 Swagger 统计成功请求。为覆盖未知结果，模拟服务会在 preview 环境丢失写入响应并推进修订号，测试仅在临时数据库中提前到期对应租约，由真实服务完成核对。退出时关闭服务并清理临时数据库容器。
