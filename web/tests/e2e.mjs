import { coverage, checkResolve } from "./contract.mjs";
import assert from "node:assert/strict";
import { workbench } from "./harness.mjs";

await workbench(async (page, expirePreviewLease) => {
  const verify = coverage(page);
  const button = (name, root = page) =>
    root.getByRole("button", { name, exact: true });
  const click = (name, root) => button(name, root).click();
  const label = (name, root = page) => root.getByLabel(name, { exact: true });
  const dialog = page.getByRole("dialog");
  const wait = (text) =>
    page.getByText(text, { exact: true }).first().waitFor();
  const fill = (name, value, root = page) => label(name, root).fill(value);

  async function confirm() {
    await click("确认", dialog);
    await dialog.waitFor({ state: "hidden" });
  }

  async function switchScope(project) {
    await page.locator(".sidebar-foot .role-box").click();
    await dialog.waitFor();
    await label("作用域", dialog).selectOption(project ? "project" : "tenant");
    if (project) await fill("Project ID", "project", dialog);
    await click("应用范围", dialog);
    await dialog.waitFor({ state: "hidden" });
    await page
      .locator(".ws-project")
      .filter({ hasText: "tenant / " + (project ? "project" : "租户共享") })
      .waitFor();
  }

  async function publishFromPlayground(number, deleteAfter = false) {
    await click("保存为新版本");
    await dialog.waitFor();
    await fill("提交说明", "Release " + number, dialog);
    if (deleteAfter) await label("发布后删除草稿", dialog).check();
    await confirm();
    const note = page
      .getByRole("status")
      .filter({ hasText: "已发布 v" + number })
      .first();
    await note.waitFor();
    assert.equal((await note.innerText()).includes("已保留"), !deleteAfter);
  }

  async function openNav(text) {
    await page.locator(".sidebar .nav-btn", { hasText: text }).first().click();
  }

  async function createPrompt(name, type, requireEval = false) {
    await openNav("Prompts");
    await click("+ 新建 Prompt", page.locator(".topbar"));
    await dialog.waitFor();
    if (type === "chat") {
      await dialog
        .locator(".opt-card", { hasText: "Chat（对话模板）" })
        .click();
    }
    await fill("名称", name, dialog);
    if (requireEval) await label("生产提升需要通过评测", dialog).check();
    await click("创建", dialog);
    await dialog.waitFor({ state: "hidden" });
    await page.getByLabel("选择 Prompt").waitFor();
  }

  async function createSnippet(name, content) {
    await openNav("公共片段");
    await click("+ 新建片段", page.locator(".topbar"));
    await dialog.waitFor();
    await fill("名称", name, dialog);
    await click("创建", dialog);
    await dialog.waitFor({ state: "hidden" });
    await page.getByRole("heading", { name, exact: true }).waitFor();
    await fill("片段正文", content);
  }

  async function checkDependents(expectActive) {
    await switchScope(false);
    await openNav("公共片段");
    await page.locator("tbody tr", { hasText: "Rules" }).click();
    await page.getByRole("heading", { name: "Rules", exact: true }).waitFor();
    await page.locator(".ver-item", { hasText: "v1" }).click();
    await page.getByRole("button", { name: /受影响的 Prompt/ }).click();
    const historical = page.locator('[aria-label="历史引用"]');
    await historical.getByText("Greeting v2").waitFor();
    if (expectActive) {
      const live = page.locator('[aria-label="当前引用"]');
      await live.getByText("Greeting v1").waitFor();
      await live
        .locator("tbody")
        .getByText(/production/)
        .waitFor();
      assert.equal(await historical.getByText("Greeting v1").count(), 0);
    } else {
      await historical.getByText("Greeting v1").waitFor();
    }
  }

  // 1. Connect in tenant-shared scope and create tenant snippet Rules v1
  await fill("Bearer Token", "e2e-token");
  await fill("Tenant ID", "tenant");
  await label("作用域").selectOption("tenant");
  await click("连接");
  await page.locator(".ws-project", { hasText: "tenant / 租户共享" }).waitFor();

  await createSnippet("Rules", "Be concise.");
  await click("发布新版本", page.locator(".topbar"));
  await dialog.waitFor();
  await fill("提交说明", "Release 1", dialog);
  await label("发布后删除草稿", dialog).check();
  await confirm();
  await wait("尚无草稿");
  console.log("PASS tenant snippet v1 and delete after publish");

  // 2. Switch to project scope & verify persistence across reload
  await switchScope(true);
  await page.reload();
  await page.locator(".ws-project", { hasText: "tenant / project" }).waitFor();

  // 3. Create Greeting (text) in project scope, insert tenant snippet via picker, configure variable via chip!
  await createPrompt("Greeting", "text");
  await click("+ 插入公共片段");
  await dialog.waitFor();
  await fill("引用别名", "rules", dialog);
  await click("确认插入", dialog);
  await dialog.waitFor({ state: "hidden" });

  await fill("文本模板", "{{> rules}} Hello {{name}}!");
  // Configure {{name}} as required via the prototype variable chip modal
  await page.locator(".var-chip", { hasText: "{{name}}" }).click();
  await dialog.waitFor();
  await dialog.getByRole("checkbox").check();
  await click("保存规则", dialog);
  await dialog.waitFor({ state: "hidden" });

  // Switch right pane to 完整提示词预览 -> missing required variable triggers InvalidPromptVariables
  await click("完整提示词预览");
  await click("▶ 渲染预览");
  await page
    .getByRole("alert")
    .filter({ hasText: /InvalidPromptVariables.*variables.name/ })
    .waitFor();

  await fill("变量 name", "Ada");
  await click("▶ 渲染预览");
  await page
    .locator(".output-box", { hasText: "Be concise. Hello Ada!" })
    .waitFor();
  await page.locator(".output-box", { hasText: "variablesDigest:" }).waitFor();
  await page.locator(".output-box", { hasText: "snippetURIs:" }).waitFor();
  console.log(
    "PASS project scope, shared snippet picker, variable chip modal, rendered preview and manifest",
  );

  if (process.env.STUDIO_SCREENSHOT) {
    await page.screenshot({ path: process.env.STUDIO_SCREENSHOT });
  }

  // 4. Publish v1, test unsaved inline Playground run, then save & publish v2
  await publishFromPlayground(1);
  await fill("文本模板", "{{> rules}} Welcome {{name}}!");
  await click("模型回复");
  await click("▶ 运行 (⌘↵)");
  await page
    .locator(".output-box", {
      hasText: "test-model / Be concise. Welcome Ada!",
    })
    .waitFor();
  console.log("PASS unsaved inline Playground run with tenant-shared snippet");

  await page.getByRole("button", { name: /点击保存草稿|保存草稿/ }).click();
  await publishFromPlayground(2);

  // 5. Open Prompt Detail -> verify versions v1/v2 & both diff modes
  await click("版本与上线");
  await page.getByRole("heading", { name: "Greeting", exact: true }).waitFor();
  await click("与基线对比");
  await page.locator(".d2h-file-side-diff").first().waitFor();
  await click("统一");
  await page.locator(".d2h-file-diff").first().waitFor();
  assert.match(await page.locator(".diff").innerText(), /Hello/);
  assert.match(await page.locator(".diff").innerText(), /Welcome/);

  // 6. Check historical dependents on tenant snippet Rules
  await checkDependents(false);
  console.log("PASS versions v1/v2, both diff modes and historical dependents");

  // 7. Return to project scope, enable prodRequireEval via Protection Settings toggle, test Compare Mode
  await switchScope(true);
  await openNav("Prompts");
  await page.locator("tbody tr", { hasText: "Greeting" }).click();
  await click("发布记录与设置");
  await label("生产提升需要通过评测").check();
  await page
    .getByRole("status")
    .filter({ hasText: "已更新上线保护设置" })
    .first()
    .waitFor();

  // Compare Mode: 2 versions x 2 models
  await click("▶ 在 Playground 调试");
  await click("+ 添加对比");
  await label("方案 A 目标").selectOption("v2");
  await label("方案 B 目标").selectOption("v1");
  await fill("方案 A 模型", "alpha");
  await fill("方案 B 模型", "beta");
  await fill("对比变量 JSON", '{"name":"Ada"}');
  await click("▶ 全部运行对比");
  await page
    .locator(".compare-cols", { hasText: "alpha / Be concise. Hello Ada!" })
    .waitFor();
  await page
    .locator(".compare-cols", { hasText: "beta / Be concise. Welcome Ada!" })
    .waitFor();
  console.log("PASS Compare Mode 2 versions x 2 models");

  if (process.env.STUDIO_PLAYGROUND_SCREENSHOT) {
    await page.screenshot({ path: process.env.STUDIO_PLAYGROUND_SCREENSHOT });
  }

  // 8. Verify EvalGateFailed when promoting v1 to production before eval
  await click("版本与上线");
  await click("发布记录与设置");
  const prod = page.locator('section[aria-label="production"]');
  await prod.getByText("需通过评测").waitFor();
  await click("提升版本", prod);
  await dialog.waitFor();
  await label("目标版本", dialog).selectOption("1");
  await dialog.getByText(/→ v1 · 兼容/).waitFor();
  await click("确认", dialog);
  await dialog
    .getByRole("alert")
    .filter({ hasText: "EvalGateFailed" })
    .waitFor();
  await click("取消", dialog);
  await dialog.waitFor({ state: "hidden" });

  // 9. Run Golden Set eval on v1 with baseline v2, verify detail & runId
  await openNav("评测与回放");
  await label("评测版本").selectOption("1");
  await label("基线版本").selectOption("2");
  await click("填入示例");
  await click("运行评测");
  await page.locator("tbody tr").first().getByText("passed").waitFor();
  await click("查看明细", page.locator("tbody tr").first());
  await page
    .locator('[aria-label="评测明细"]', {
      hasText: "test-model / Be concise. Hello Ada!",
    })
    .waitFor();
  const runId = await page
    .locator('[aria-label="评测明细"] code')
    .first()
    .innerText();
  assert.match(runId, /^[a-f0-9-]{36}$/);
  console.log("PASS EvalGateFailed and Golden Set evaluation with baseline");

  if (process.env.STUDIO_EVAL_SCREENSHOT) {
    await page.screenshot({ path: process.env.STUDIO_EVAL_SCREENSHOT });
  }

  // 10. Promote v1 to production (now passes eval gate!) and verify rollback refuses never-released v2
  await openNav("Prompts");
  await page.locator("tbody tr", { hasText: "Greeting" }).click();
  await click("发布记录与设置");
  await click("提升版本", prod);
  await dialog.waitFor();
  await label("目标版本", dialog).selectOption("1");
  await dialog.getByText(/→ v1 · 兼容/).waitFor();
  await confirm();
  await prod.getByText("v1", { exact: true }).waitFor();
  await page.locator("tbody tr").first().getByText(runId).waitFor();
  assert.equal(await button("回滚", prod).isDisabled(), true);
  console.log("PASS eval-gated production promotion and rollback protection");

  // 11. Agent Canary Rollout (start 10% inherited defaults -> adjust 50% -> promote -> start {} -> rollback with migrate) + Metrics
  await click("效果与灰度");
  const rollout = page.locator('section[aria-label="Agent 灰度发布"]');
  const runRollout = async (action, rev, weight, defaults) => {
    await label("灰度操作", rollout).selectOption("agent_canary_" + action);
    if (action === "start") {
      await label("目标 Prompt 版本", rollout).selectOption("1");
      if (defaults)
        await fill("Prompt 默认值（可选）", JSON.stringify(defaults), rollout);
    }
    if (weight) await fill("灰度权重（%）", String(weight), rollout);
    if (action === "rollback") {
      await fill("灰度原因", "Regression", rollout);
      await rollout.getByRole("checkbox").check();
    }
    const sending = page.waitForRequest((r) =>
      r.url().endsWith("/agent-rollout"),
    );
    await click("提交灰度操作", rollout);
    assert.deepEqual((await sending).postDataJSON().promptDefaults, defaults);
    await rollout.getByText("support · r" + rev).waitFor();
    assert.equal(
      await label("预期灰度修订号", rollout).inputValue(),
      String(rev),
    );
  };
  await fill("Agent ID", "support", rollout);
  await runRollout("start", 1, 10);
  await rollout.getByText("灰度 10%").waitFor();
  await rollout.getByText("已迁移 0 个会话").waitFor();
  await runRollout("adjust", 2, 50);
  await rollout.getByText("灰度 50%").waitFor();
  await runRollout("promote", 3);
  await rollout.getByText("主版本 v4").waitFor();
  await runRollout("start", 4, 10, {});
  assert.equal(await label("Prompt 默认值（可选）", rollout).inputValue(), "");
  await runRollout("rollback", 5);
  await rollout.getByText("已迁移 2 个会话").waitFor();
  await rollout.getByText("灰度 0%").waitFor();
  console.log("PASS Agent canary start/adjust/promote/rollback lifecycle");

  // Metrics filter
  await fill("筛选 Agent ID", "support");
  const refreshed = page.waitForResponse(
    (r) => r.url().includes("/metrics?agentID=support") && r.ok(),
  );
  await click("刷新", page.locator(".card", { hasText: "运行指标对比" }));
  await refreshed;
  const groups = page.getByRole("table", { name: "运行指标对比" });
  assert.equal(await groups.locator("tbody tr").count(), 2);
  assert.match(
    await groups.innerText(),
    /primary.*95.0%.*51.0.*98.0.*5600.*canary.*100.0%/s,
  );
  console.log("PASS Agent metrics by version and bucket");

  // 12. Disable eval gate -> promote v2 -> rollback v1 -> verify audit filter & checkResolve & active dependents
  await click("发布记录与设置");
  await label("生产提升需要通过评测").uncheck();
  await page
    .getByRole("status")
    .filter({ hasText: "已更新上线保护设置" })
    .first()
    .waitFor();

  // Promote v2
  await click("提升版本", prod);
  await dialog.waitFor();
  await label("目标版本", dialog).selectOption("2");
  await dialog.getByText(/→ v2 · 兼容/).waitFor();
  await confirm();
  await prod.getByText("v2", { exact: true }).waitFor();

  // Rollback to v1
  await click("回滚", prod);
  await dialog.waitFor();
  await label("目标版本", dialog).selectOption("1");
  await fill("操作原因", "Restore previous behavior", dialog);
  await confirm();
  await prod.getByText("v1", { exact: true }).waitFor();
  const filteredAudits = page.waitForResponse(
    (r) => r.url().includes("/audits?alias=production") && r.ok(),
  );
  await label("筛选环境").selectOption("production");
  await filteredAudits;
  await page.locator(".card", { hasText: "发布与回滚记录（3）" }).waitFor();
  assert.equal(await page.locator("tbody tr").count(), 3);
  assert.match(
    await page.locator("tbody tr").first().innerText(),
    /rollback.*v2 → v1.*succeeded.*Restore previous behavior/s,
  );

  await checkResolve(page);
  await checkDependents(true);
  console.log(
    "PASS promote v2, rollback v1, resolve GET/POST, active dependents",
  );

  // 13. Preview lease expiration -> unknown audit -> manual resolution
  await switchScope(true);
  await openNav("Prompts");
  await page.locator("tbody tr", { hasText: "Greeting" }).click();
  await click("发布记录与设置");
  const preview = page.locator('section[aria-label="preview"]');
  await click("提升版本", preview);
  await dialog.waitFor();
  await label("目标版本", dialog).selectOption("2");
  await dialog.getByText(/→ v2 · 兼容/).waitFor();
  await confirm();
  await wait("pending");
  assert.equal(expirePreviewLease(), "UPDATE 1");
  for (let i = 0; i < 16; i++) {
    await click("刷新", page.locator(".card", { hasText: "发布与回滚记录" }));
    if (await button("处理未知结果").first().isVisible()) break;
    await page.waitForTimeout(500);
  }
  await button("处理未知结果").first().click();
  await dialog.waitFor();
  await label("核实结果", dialog).selectOption("succeeded");
  await fill("处理依据", "Verified transition with upstream", dialog);
  await confirm();
  await wait("Verified transition with upstream");
  console.log(
    "PASS lease expiration reconciliation and manual audit resolution",
  );

  // 14. Clone draft from v1, delete draft, concurrent 409 conflict preservation & reload
  await click("▶ 在 Playground 调试");
  await page.getByRole("button", { name: /^草稿/ }).click();
  await click("+ 新建 / 从版本复制草稿");
  await dialog.waitFor();
  await label("从已发布版本复制（可选）", dialog).selectOption("1");
  await confirm();
  assert.equal(
    await label("文本模板").inputValue(),
    "{{> rules}} Hello {{name}}!",
  );
  await page.getByRole("button", { name: /^草稿/ }).click();
  await click("删除当前草稿");
  await dialog.waitFor();
  await confirm();
  await label("文本模板").waitFor();
  assert.equal(
    await label("文本模板").inputValue(),
    "{{> rules}} Welcome {{name}}!",
  );

  const other = await page.context().newPage();
  await other.goto(page.url());
  await other.getByLabel("文本模板").fill("Concurrent revision");
  await other.getByRole("button", { name: /点击保存草稿|保存草稿/ }).click();
  await other
    .getByRole("status")
    .filter({ hasText: "已保存草稿" })
    .first()
    .waitFor();
  await other.close();

  await fill("文本模板", "Local revision");
  await page.getByRole("button", { name: /点击保存草稿|保存草稿/ }).click();
  await page.getByText(/修订冲突（409）/).waitFor();
  assert.equal(await label("文本模板").inputValue(), "Local revision");
  page.once("dialog", (d) => d.accept());
  await click("刷新最新草稿");
  await page.getByText(/修订冲突（409）/).waitFor({ state: "hidden" });
  assert.equal(await label("文本模板").inputValue(), "Concurrent revision");
  console.log(
    "PASS clone draft, delete draft, 409 conflict with edits preserved",
  );

  // 15. Chat prompt with placeholders, outputSchema, params, breaking change forced promotion, metadata update & archive
  await createPrompt("Chat", "chat", true);
  await fill("消息模板", "Reply to the conversation");
  await click("+ 历史占位");
  await click("展开配置");
  await fill("outputSchema", '{"type":"object"}');
  await click("⚙ 参数");
  await fill("temperature", "0.5");

  await click("完整提示词预览");
  await click("▶ 渲染预览");
  await page
    .getByRole("alert")
    .filter({ hasText: "placeholders.history" })
    .waitFor();
  await fill(
    "history 消息数组",
    '[{"role":"assistant","content":"Earlier response"}]',
  );
  await click("▶ 渲染预览");
  await page.locator(".chat-bubble", { hasText: "Earlier response" }).waitFor();
  await publishFromPlayground(1);

  // Disable eval gate on Chat and promote v1
  await click("版本与上线");
  await click("发布记录与设置");
  assert.equal(await label("生产提升需要通过评测").isChecked(), true);
  await label("生产提升需要通过评测").uncheck();
  await page
    .getByRole("status")
    .filter({ hasText: "已更新上线保护设置" })
    .first()
    .waitFor();
  await click("提升版本", prod);
  await dialog.waitFor();
  await label("目标版本", dialog).selectOption("1");
  await dialog.getByText(/→ v1 · 兼容/).waitFor();
  await confirm();
  await prod.getByText("v1", { exact: true }).waitFor();

  // Introduce breaking change (new required variable team) -> publish v2 -> forced promotion
  await click("▶ 在 Playground 调试");
  await fill("消息模板", "Reply to {{team}}");
  await page.locator(".var-chip", { hasText: "{{team}}" }).click();
  await dialog.waitFor();
  await dialog.getByRole("checkbox").check();
  await click("保存规则", dialog);
  await dialog.waitFor({ state: "hidden" });
  await page.getByRole("button", { name: /点击保存草稿|保存草稿/ }).click();
  await publishFromPlayground(2);

  await click("版本与上线");
  await click("发布记录与设置");
  await click("提升版本", prod);
  await dialog.waitFor();
  await label("目标版本", dialog).selectOption("2");
  await dialog.getByText(/→ v2 · 存在破坏性变更/).waitFor();
  assert.equal(await button("确认", dialog).isDisabled(), true);
  await label("强制切换", dialog).check();
  await fill("操作原因", "Migrated chat clients", dialog);
  await confirm();
  await prod.getByText("v2", { exact: true }).waitFor();
  await wait("Migrated chat clients");
  console.log("PASS breaking change warning and forced promotion with reason");

  // Edit metadata & archive
  await click("编辑资产");
  await dialog.waitFor();
  await fill("用途说明", "Test chat asset", dialog);
  await click("保存修改", dialog);
  await dialog.waitFor({ state: "hidden" });
  await click("归档");
  await dialog.waitFor();
  await click("确认归档", dialog);
  await dialog.waitFor({ state: "hidden" });
  await page.locator(".topbar .pill-red", { hasText: "已归档" }).waitFor();

  await click("← Prompts");
  await label("包含已归档").check();
  await page
    .locator("tbody tr", { hasText: "Chat" })
    .getByText("Test chat asset")
    .waitFor();
  console.log("PASS metadata edit, archive, and includeArchived filter");

  verify();
});
