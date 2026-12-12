import { coverage, checkResolve } from "./contract.mjs";
import assert from "node:assert/strict";
import { workbench } from "./harness.mjs";
await workbench(async (page, expirePreviewLease) => {
  const verify = coverage(page);
  const button = (name, root = page) =>
    root.getByRole("button", { name, exact: true });
  const click = (name, root) => button(name, root).click();
  const label = (name) => page.getByLabel(name, { exact: true });
  const dialog = page.getByRole("dialog");
  const wait = (text) =>
    page.getByText(text, { exact: true }).first().waitFor();
  const fill = (name, value) => label(name).fill(value);
  async function confirm() {
    await click("确认", dialog);
    await dialog.waitFor({ state: "hidden" });
  }
  async function create(name, type) {
    await click("＋ 新建");
    await fill("资产名称", name);
    if (type) await dialog.getByLabel("类型").selectOption(type);
    if (type === "chat") await label("生产提升需要通过评测").check();
    await click("创建资产", dialog);
    await page.getByRole("heading", { name, exact: true }).waitFor();
    await click("＋ 新建草稿");
    if (!type) await fill("片段正文", "Be concise.");
    await confirm();
  }
  async function publish(number, deleteAfter = false) {
    await click("发布版本");
    await fill("提交说明", "Release " + number);
    if (deleteAfter) await label("发布后删除草稿").check();
    await confirm();
    const note = page
      .getByRole("status")
      .filter({ hasText: "已发布 v" + number });
    await note.waitFor();
    assert.equal((await note.innerText()).includes("已保留"), !deleteAfter);
  }
  async function scope(project) {
    await label("作用域").selectOption({
      label: project ? "项目" : "租户共享",
    });
    if (project) await fill("Project ID", "project");
    await click("应用范围");
    await wait("tenant / " + (project ? "project" : "租户共享"));
  }
  async function dependencies(active) {
    await scope(false);
    await click("Snippets");
    await click("引用关系");
    const historical = page.locator('[aria-label="历史引用"]');
    await historical.getByText("Greeting v2").waitFor();
    if (active) {
      const live = page.locator('[aria-label="当前引用"]');
      await live.getByText("Greeting v1").waitFor();
      await live.getByText("production").waitFor();
      assert.equal(await historical.getByText("Greeting v1").count(), 0);
    } else await historical.getByText("Greeting v1").waitFor();
  }
  const prod = page.locator('section[aria-label="production"]');
  async function release(version, rollback = false) {
    await click(rollback ? "回滚" : "提升版本", prod);
    if (rollback) {
      assert.deepEqual(
        await dialog
          .getByLabel("目标版本")
          .locator("option")
          .evaluateAll((options) => options.map((o) => o.value)),
        [String(version)],
      );
    }
    await dialog.getByLabel("目标版本").selectOption(String(version));
    await dialog.getByText(new RegExp("→ v" + version + " · 兼容")).waitFor();
    if (rollback)
      await dialog.getByLabel("操作原因").fill("Restore previous behavior");
    await confirm();
    await prod.getByText("v" + version, { exact: true }).waitFor();
    await page.locator("tbody tr").first().getByText("succeeded").waitFor();
  }
  await fill("Bearer Token", "e2e-token");
  await fill("Tenant ID", "tenant");
  await click("连接");
  await click("Snippets");
  await create("Rules");
  await publish(1, true);
  await wait("尚无草稿");
  console.log("PASS tenant snippet v1 and delete after publish");
  await scope(true);
  await page.reload();
  await wait("tenant / project");
  await create("Greeting", "text");
  await fill("文本模板", "{{> rules}} Hello {{name}}!");
  await click("＋ 添加引用");
  await fill("片段别名", "rules");
  await label("快速选择片段").selectOption({ label: "Rules · v1 · 租户共享" });
  await page.waitForFunction(
    () => document.querySelector('[aria-label="artifactURI"]')?.value,
  );
  assert.match(
    await label("artifactURI").inputValue(),
    /^artifact:\/\/tenant\/artifacts\/prompt-snippet\/.+\/versions\/v1$/,
  );
  await fill(
    "variablesSchema",
    JSON.stringify(
      {
        type: "object",
        properties: { name: { type: "string" } },
        required: ["name"],
      },
      null,
      2,
    ),
  );
  await click("保存并渲染");
  await page
    .getByRole("alert")
    .filter({ hasText: /InvalidPromptVariables.*variables.name/ })
    .waitFor();
  await fill("变量 name", "Ada");
  await click("渲染");
  await wait("Be concise. Hello Ada!");
  await wait("variablesDigest");
  await wait("snippetURIs");
  console.log(
    "PASS project scope, shared snippet, missing variable field, rendered text and manifest",
  );
  if (process.env.STUDIO_SCREENSHOT)
    await page.screenshot({
      path: process.env.STUDIO_SCREENSHOT,
      fullPage: true,
    });
  await publish(1);
  await fill("文本模板", "{{> rules}} Welcome {{name}}!");
  await click("调试当前编辑");
  await fill("变量 JSON", '{"name":"Ada"}');
  await click("运行对比");
  await wait("test-model / Be concise. Welcome Ada!");
  await click("收起调试");
  console.log("PASS unsaved inline source and tenant-shared snippet");
  await click("保存草稿");
  await publish(2);
  await click("版本与对比");
  await wait("Be concise. Welcome {{name}}!");
  await page.locator(".d2h-file-side-diff").first().waitFor();
  await click("统一");
  await page.locator(".d2h-file-diff").first().waitFor();
  assert.match(await page.locator(".diff").innerText(), /Hello/);
  assert.match(await page.locator(".diff").innerText(), /Welcome/);
  await dependencies(false);
  console.log("PASS versions v1/v2, both diff modes and historical dependents");
  await scope(true);
  await click("编辑资产");
  await label("生产提升需要通过评测").check();
  await click("保存修改");
  await dialog.waitFor({ state: "hidden" });
  await click("Playground");
  await page.getByLabel("目标版本").selectOption("v2");
  await page.getByLabel("对比版本").selectOption("v1");
  await fill("模型", "alpha");
  await fill("对比模型", "beta");
  await fill("变量 JSON", '{"name":"Ada"}');
  await click("运行对比");
  await wait("alpha / Be concise. Hello Ada!");
  await wait("beta / Be concise. Welcome Ada!");
  assert.equal(await page.locator(".matrix article").count(), 4);
  if (process.env.STUDIO_PLAYGROUND_SCREENSHOT)
    await page.screenshot({
      path: process.env.STUDIO_PLAYGROUND_SCREENSHOT,
      fullPage: true,
    });
  console.log("PASS 2 versions × 2 models and scoped Playground");
  await click("发布与审计");
  await prod.getByText("需通过评测").waitFor();
  await click("提升版本", prod);
  await dialog.getByLabel("目标版本").selectOption("1");
  await dialog.getByText(/→ v1 · 兼容/).waitFor();
  await confirm();
  await page.getByRole("alert").filter({ hasText: "EvalGateFailed" }).waitFor();
  await click("评测");
  await page.getByLabel("评测版本").selectOption("1");
  await page.getByLabel("基线版本").selectOption("2");
  await click("填入示例");
  await click("运行评测");
  await wait("passed");
  await click("查看明细");
  await wait("test-model / Be concise. Hello Ada!");
  const runId = await page
    .locator('[aria-label="评测明细"] code')
    .first()
    .innerText();
  if (process.env.STUDIO_EVAL_SCREENSHOT)
    await page.screenshot({
      path: process.env.STUDIO_EVAL_SCREENSHOT,
      fullPage: true,
    });
  assert.match(runId, /^[a-f0-9-]{36}$/);
  await click("发布与审计");
  await release(1);
  await page.locator("tbody tr").first().getByText(runId).waitFor();
  await prod.locator("button.primary:enabled").waitFor();
  assert.equal(await button("回滚", prod).isDisabled(), true);
  console.log("PASS rollback refuses never-released v2 while v1 is live");
  console.log(
    "PASS EvalGateFailed, golden set with baseline, passed promotion and evaluation audit",
  );
  const rollout = page.locator('section[aria-label="Agent 灰度发布"]');
  const update = async (action, rev, weight, defaults) => {
    await label("灰度操作").selectOption("agent_canary_" + action);
    if (action === "start") {
      await label("目标 Prompt 版本").selectOption("1");
      if (defaults)
        await fill("Prompt 默认值（可选）", JSON.stringify(defaults));
    }
    if (weight) await fill("灰度权重（%）", String(weight));
    if (action === "rollback") {
      await fill("灰度原因", "Regression");
      await rollout.getByRole("checkbox").check();
    }
    const sending = page.waitForRequest((r) =>
      r.url().endsWith("/agent-rollout"),
    );
    await click("提交灰度操作", rollout);
    assert.deepEqual((await sending).postDataJSON().promptDefaults, defaults);
    await wait("support · r" + rev);
    await page
      .locator("tbody tr")
      .first()
      .filter({ hasText: "agent_canary_" + action })
      .getByText("succeeded")
      .waitFor();
    assert.equal(await label("预期灰度修订号").inputValue(), String(rev));
  };
  await fill("Agent ID", "support");
  await update("start", 1, 10);
  await wait("灰度 10%");
  await wait("已迁移 0 个会话");
  await update("adjust", 2, 50);
  await wait("灰度 50%");
  await update("promote", 3);
  await wait("主版本 v4");
  await page.locator("tbody tr").first().getByText(runId).waitFor();
  await update("start", 4, 10, {});
  assert.equal(await label("Prompt 默认值（可选）").inputValue(), "");
  await update("rollback", 5);
  await wait("已迁移 2 个会话");
  await wait("灰度 0%");
  await page.locator("tbody tr").first().getByText("Agent support").waitFor();
  console.log(
    "PASS Agent start 10% with inherited defaults, adjust 50%, eval-gated promotion, clear defaults and migrate on rollback",
  );
  await click("运行指标");
  await wait("secondary");
  await fill("筛选 Agent ID", "support");
  const refreshed = page.waitForResponse(
    (r) => r.url().includes("/metrics?agentID=support") && r.ok(),
  );
  await click("刷新");
  await refreshed;
  await wait("0.061000");
  const groups = page.getByRole("table", { name: "运行指标对比" });
  assert.equal(await groups.locator("tbody tr").count(), 2);
  assert.match(
    await groups.innerText(),
    /primary.*95.0%.*51.0.*98.0.*5600.*canary.*100.0%/s,
  );
  console.log(
    "PASS Agent metrics by version and bucket with filter and service-key fallback",
  );
  await click("发布与审计");
  await click("编辑资产");
  await label("生产提升需要通过评测").uncheck();
  await click("保存修改");
  await dialog.waitFor({ state: "hidden" });
  await release(2);
  await release(1, true);
  await label("筛选环境").selectOption("production");
  assert.equal(await page.locator("tbody tr").count(), 3);
  assert.match(
    await page.locator("tbody tr").first().innerText(),
    /rollback.*v2 → v1.*succeeded.*Restore previous behavior/s,
  );
  await checkResolve(page);
  await dependencies(true);
  console.log(
    "PASS production compatibility, promote v1, promote v2, rollback v1, audit, active and historical dependents",
  );
  await scope(true);
  await click("发布与审计");
  const preview = page.locator('section[aria-label="preview"]');
  await click("提升版本", preview);
  await dialog.getByText(/→ v2 · 兼容/).waitFor();
  await confirm();
  await wait("pending");
  assert.equal(expirePreviewLease(), "UPDATE 1");
  for (let i = 0; i < 16; i++) {
    await click("刷新");
    if (await button("处理未知结果").isVisible()) break;
    await page.waitForTimeout(500);
  }
  await click("处理未知结果");
  await dialog.getByLabel("核实结果").selectOption("succeeded");
  await fill("处理依据", "Verified transition with upstream");
  await confirm();
  await wait("Verified transition with upstream");
  console.log(
    "PASS lost acknowledgement, real lease reconciliation and manual resolution",
  );
  await click("草稿");
  await click("＋ 新建草稿");
  await fill("从版本复制", "1");
  await confirm();
  assert.equal(
    await label("文本模板").inputValue(),
    "{{> rules}} Hello {{name}}!",
  );
  await click("删除草稿");
  await confirm();
  await label("文本模板").waitFor();
  assert.equal(
    await label("文本模板").inputValue(),
    "{{> rules}} Welcome {{name}}!",
  );
  const other = await page.context().newPage();
  await other.goto(page.url());
  await other.getByLabel("文本模板").fill("Concurrent revision");
  await click("保存草稿", other);
  await other.getByRole("status").filter({ hasText: "已保存" }).waitFor();
  await other.close();
  await fill("文本模板", "Local revision");
  await click("保存草稿");
  await page.getByText(/修订冲突（409）/).waitFor();
  assert.equal(await label("文本模板").inputValue(), "Local revision");
  page.once("dialog", (d) => d.accept());
  await click("刷新");
  await page.getByText(/修订冲突（409）/).waitFor({ state: "hidden" });
  assert.equal(await label("文本模板").inputValue(), "Concurrent revision");
  console.log(
    "PASS clone, delete, concurrent 409 with edits preserved, reload",
  );
  await create("Chat", "chat");
  await click("编辑资产");
  assert.equal(await label("生产提升需要通过评测").isChecked(), true);
  await label("生产提升需要通过评测").uncheck();
  await click("保存修改");
  await dialog.waitFor({ state: "hidden" });
  await fill("消息模板", "Reply to the conversation");
  await click("＋ 添加消息");
  await label("消息角色").last().selectOption("placeholder");
  await fill("占位符名称", "history");
  await fill("outputSchema", '{"type":"object"}');
  await page.locator("summary").click();
  await fill("temperature", "0.5");
  await click("保存并渲染");
  await page
    .getByRole("alert")
    .filter({ hasText: "placeholders.history" })
    .waitFor();
  await page
    .getByLabel(/history.*消息数组/)
    .fill('[{"role":"assistant","content":"Earlier response"}]');
  await click("渲染");
  await page.locator("pre").filter({ hasText: "Earlier response" }).waitFor();
  await publish(1);

  await click("发布与审计");
  await release(1);
  await click("草稿");
  await fill("消息模板", "Reply to {{team}}");
  await fill(
    "variablesSchema",
    JSON.stringify({
      type: "object",
      properties: { team: { type: "string" } },
      required: ["team"],
    }),
  );
  await click("保存草稿");
  await publish(2);
  await click("发布与审计");
  await click("提升版本", prod);
  await dialog.getByText(/→ v2 · 存在破坏性变更/).waitFor();
  assert.equal(await button("确认", dialog).isDisabled(), true);
  await dialog.getByLabel("强制切换").check();
  await dialog.getByLabel("操作原因").fill("Migrated chat clients");
  await confirm();
  await prod.getByText("v2", { exact: true }).waitFor();
  await wait("Migrated chat clients");
  console.log(
    "PASS production breaking change warning and forced promotion with reason",
  );
  await click("编辑资产");
  await fill("描述", "Test chat asset");
  await click("保存修改");
  await wait("Test chat asset");
  await click("归档");
  await click("确认归档");
  await page.locator(".heading").getByText("已归档").waitFor();
  await label("包含已归档").check();
  await label("类型筛选").selectOption("chat");
  await fill("搜索资产", "Chat");
  await page.locator(".assets").getByText("Chat", { exact: true }).waitFor();
  assert.equal(await page.locator(".assets button").count(), 1);
  await page.setViewportSize({ width: 390, height: 844 });
  assert.equal(
    await page.evaluate(() => document.documentElement.scrollWidth),
    390,
  );
  console.log(
    "PASS chat placeholder validation/render, edit, archive, search, filtering, mobile width",
  );
  verify();
});
