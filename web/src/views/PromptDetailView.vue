<script setup lang="ts">
import { computed, reactive, ref, watch } from "vue";
import {
  allPages,
  ApiError,
  describe,
  type Client,
  type Scope,
} from "../api/client";
import AssetModal from "../components/AssetModal.vue";
import Modal from "../components/Modal.vue";
import type {
  Action,
  AgentAction,
  AgentRolloutResponse,
  Alias,
  Asset,
  Audit,
  Compatibility,
  Environment,
  EvalRun,
  Metadata,
  NewAsset,
  PromptMetricsResponse,
  Version,
  VersionSummary,
} from "../types/prompt";
import {
  envLabel,
  envPillClass,
  formatShortTime,
  parseJsonObject,
  readSchemaVariables,
  renderDiffHtml,
  versionTextForDiff,
} from "../utils/prompt";

const props = defineProps<{
  api: Client;
  scope: Scope;
  asset: Asset;
  snippets: Asset[];
}>();

const emit = defineEmits<{
  back: [];
  openPlayground: [];
  openEvals: [version?: number];
  archived: [asset: Asset];
  updated: [];
  toast: [message: string];
}>();

const versions = ref<VersionSummary[]>([]);
const versionCache = ref<Record<number, Version>>({});
const selectedVerNum = ref<number | null>(null);
const aliases = ref<Alias[]>([]);
const audits = ref<Audit[]>([]);
const aliasFilter = ref<"" | Environment>("");
const versionEvals = ref<EvalRun[]>([]);
const metricsResp = ref<PromptMetricsResponse | null>(null);
const metricsAgentFilter = ref("");

const activeTab = ref<"content" | "metrics" | "history">("content");
const showExpanded = ref(false);
const showDiff = ref(false);
const diffBaseline = ref<number | null>(null);
const diffMode = ref<"side-by-side" | "line-by-line">("side-by-side");
const loading = ref(false);
const actionError = ref("");

// Agent rollout state
const rolloutForm = reactive({
  agentID: "",
  action: "agent_canary_start" as AgentAction,
  expectedRolloutRevision: 0,
  targetVersion: 0,
  subAgentName: "",
  canaryWeight: 10,
  promptDefaults: "",
  forceMigrateActiveSessions: false,
  reason: "",
  evalRunId: "",
  busy: false,
  error: "",
});
const lastRollout = ref<AgentRolloutResponse | null>(null);

// Modals
const editModalOpen = ref(false);
const archiveModal = reactive({ open: false, busy: false, error: "" });
const codeModal = reactive({ open: false, lang: "go" as "go" | "curl" });
const evalDetailModal = reactive<{
  open: boolean;
  run: EvalRun | null;
  loading: boolean;
}>({ open: false, run: null, loading: false });

const deployModal = reactive<{
  open: boolean;
  env: Environment;
  action: Action;
  targetVersion: number;
  compat: Compatibility | null;
  checking: boolean;
  force: boolean;
  reason: string;
  evalRunId: string;
  busy: boolean;
  error: string;
}>({
  open: false,
  env: "production",
  action: "promote",
  targetVersion: 0,
  compat: null,
  checking: false,
  force: false,
  reason: "",
  evalRunId: "",
  busy: false,
  error: "",
});

const resolveModal = reactive<{
  open: boolean;
  audit: Audit | null;
  resolvedStatus: "succeeded" | "failed";
  reason: string;
  toAliasRevision: string;
  busy: boolean;
  error: string;
}>({
  open: false,
  audit: null,
  resolvedStatus: "succeeded",
  reason: "",
  toAliasRevision: "",
  busy: false,
  error: "",
});

const assetApi = computed(() => props.api.asset(props.asset.id));
const selectedVersion = computed<Version | null>(() =>
  selectedVerNum.value !== null
    ? (versionCache.value[selectedVerNum.value] ?? null)
    : null,
);

const unknownAudits = computed(() =>
  audits.value.filter((a) => a.status === "unknown"),
);

const prodAlias = computed(
  () => aliases.value.find((a) => a.alias === "production") ?? null,
);

const envsForVersion = (num: number) =>
  aliases.value.filter((a) => a.versionNumber === num);

const aliasMap = computed<Record<Environment, Alias>>(() => {
  const empty = (env: Environment): Alias => ({
    alias: env,
    revision: 0,
    versionNumber: null,
    versionID: null,
    versionURI: null,
    updatedAt: null,
  });
  return {
    staging:
      aliases.value.find((a) => a.alias === "staging") ?? empty("staging"),
    preview:
      aliases.value.find((a) => a.alias === "preview") ?? empty("preview"),
    production:
      aliases.value.find((a) => a.alias === "production") ??
      empty("production"),
  };
});

const snippetDisplayFor = (alias: string, uri: string) => {
  const matched = props.snippets.find(
    (s) => uri && uri.startsWith(s.artifactURI + "/versions/"),
  );
  const m = uri.match(/\/versions\/v(\d+)$/);
  const ver = m
    ? Number(m[1])
    : matched && matched.latestVersion === 1
      ? 1
      : null;
  return {
    name: matched?.name ?? alias,
    ver,
  };
};

const schemaVars = computed(() => {
  const v = selectedVersion.value;
  if (!v || v.kind !== "prompt") return [];
  return readSchemaVariables(v.promptPayload.variablesSchema);
});

const diffHtmlContent = computed(() => {
  if (!showDiff.value || !selectedVersion.value) return "";
  const baseNum = diffBaseline.value;
  const baseVer = baseNum !== null ? versionCache.value[baseNum] : null;
  if (!baseVer) return "";
  return renderDiffHtml(
    `v${baseVer.number}`,
    versionTextForDiff(baseVer, showExpanded.value),
    `v${selectedVersion.value.number}`,
    versionTextForDiff(selectedVersion.value, showExpanded.value),
    diffMode.value,
  );
});

const rollbackCandidates = computed(() => {
  const env = deployModal.env;
  const current = aliasMap.value[env].versionNumber;
  if (env === "production" && props.asset.prodRequireEval) {
    const previouslyReleased = new Set(
      audits.value
        .filter((a) => a.alias === "production" && a.status === "succeeded")
        .map((a) => a.toVersion),
    );
    return versions.value.filter(
      (v) => v.number !== current && previouslyReleased.has(v.number),
    );
  }
  return versions.value.filter((v) => v.number !== current);
});

const deployVersionOptions = computed(() =>
  deployModal.action === "rollback" ? rollbackCandidates.value : versions.value,
);

const metricsSummary = computed(() => {
  const items = metricsResp.value?.items ?? [];
  if (!items.length) return null;
  const runs = items.reduce((sum, i) => sum + i.runCount, 0);
  const completed = items.reduce((sum, i) => sum + i.completedCount, 0);
  const cost = items.reduce((sum, i) => sum + i.totalCostUSD, 0);
  const tokens = items.reduce((sum, i) => sum + i.totalTokens, 0);
  return {
    runs,
    successRate: runs > 0 ? (completed / runs) * 100 : 0,
    cost,
    tokens,
  };
});

async function ensureVersionLoaded(num: number): Promise<Version | null> {
  if (versionCache.value[num]) return versionCache.value[num];
  const full = await assetApi.value.version(num);
  versionCache.value = { ...versionCache.value, [num]: full };
  return full;
}

async function loadVersionEvals(num: number) {
  try {
    versionEvals.value = await allPages((cursor) =>
      assetApi.value.listVersionEvals(num, cursor),
    );
  } catch {
    versionEvals.value = [];
  }
}

async function loadMetrics() {
  try {
    metricsResp.value = await assetApi.value.metrics(
      metricsAgentFilter.value.trim()
        ? { agentID: metricsAgentFilter.value.trim() }
        : {},
    );
  } catch {
    metricsResp.value = null;
  }
}

async function loadAudits() {
  audits.value = await allPages((cursor) =>
    assetApi.value.audits(aliasFilter.value || undefined, cursor),
  );
}

async function loadAll() {
  loading.value = true;
  actionError.value = "";
  try {
    const [, vList, aRes, auditList] = await Promise.all([
      assetApi.value.get(),
      allPages((cursor) => assetApi.value.versions(cursor)),
      assetApi.value.aliases(),
      allPages((cursor) =>
        assetApi.value.audits(aliasFilter.value || undefined, cursor),
      ),
    ]);
    versions.value = vList;
    aliases.value = aRes.items ?? [];
    audits.value = auditList;

    if (vList.length > 0) {
      if (
        selectedVerNum.value === null ||
        !vList.some((v) => v.number === selectedVerNum.value)
      ) {
        selectedVerNum.value = vList[0].number;
      }
      if (!rolloutForm.targetVersion) {
        rolloutForm.targetVersion = vList[0].number;
      }
      await ensureVersionLoaded(selectedVerNum.value);
      await loadVersionEvals(selectedVerNum.value);

      const prodNum = aliases.value.find(
        (a) => a.alias === "production",
      )?.versionNumber;
      const defaultBase =
        prodNum && prodNum !== selectedVerNum.value
          ? prodNum
          : (vList.find((v) => v.number !== selectedVerNum.value)?.number ??
            vList[0].number);
      diffBaseline.value = defaultBase;
      if (showDiff.value && defaultBase) {
        await ensureVersionLoaded(defaultBase);
      }
    } else {
      selectedVerNum.value = null;
      versionEvals.value = [];
    }
    await loadMetrics();
  } catch (e) {
    actionError.value = describe(e);
  } finally {
    loading.value = false;
  }
}

async function selectVersion(num: number) {
  selectedVerNum.value = num;
  await ensureVersionLoaded(num);
  await loadVersionEvals(num);
}

async function toggleDiff() {
  showDiff.value = !showDiff.value;
  if (showDiff.value && diffBaseline.value !== null) {
    await ensureVersionLoaded(diffBaseline.value);
  }
}

async function onChangeDiffBaseline(val: string) {
  const num = Number(val);
  diffBaseline.value = num;
  await ensureVersionLoaded(num);
}

// Deploy / Compatibility Modal
async function openDeployModal(env?: Environment, action: Action = "promote") {
  deployModal.env = env ?? "production";
  deployModal.action = action;
  deployModal.force = false;
  deployModal.reason = "";
  deployModal.evalRunId = "";
  deployModal.error = "";
  deployModal.compat = null;

  const opts =
    action === "rollback" ? rollbackCandidates.value : versions.value;
  const preferred =
    selectedVerNum.value && opts.some((v) => v.number === selectedVerNum.value)
      ? selectedVerNum.value
      : (opts[0]?.number ?? 0);
  deployModal.targetVersion = preferred;
  deployModal.open = true;
  if (preferred > 0) await runCompatibilityCheck();
}

async function runCompatibilityCheck() {
  if (!deployModal.targetVersion) {
    deployModal.compat = null;
    return;
  }
  deployModal.checking = true;
  deployModal.error = "";
  try {
    deployModal.compat = await assetApi.value.compatibility(
      deployModal.env,
      deployModal.targetVersion,
    );
  } catch (e) {
    deployModal.compat = null;
    deployModal.error = describe(e);
  } finally {
    deployModal.checking = false;
  }
}

async function onSelectDeployEnv(env: Environment) {
  deployModal.env = env;
  const opts = deployVersionOptions.value;
  if (!opts.some((v) => v.number === deployModal.targetVersion)) {
    deployModal.targetVersion = opts[0]?.number ?? 0;
  }
  await runCompatibilityCheck();
}

async function onSelectDeployAction(action: Action) {
  deployModal.action = action;
  const opts = deployVersionOptions.value;
  if (!opts.some((v) => v.number === deployModal.targetVersion)) {
    deployModal.targetVersion = opts[0]?.number ?? 0;
  }
  await runCompatibilityCheck();
}

const deployBlockedByCompat = computed(() =>
  Boolean(
    deployModal.compat &&
      !deployModal.compat.compatible &&
      (!deployModal.force || !deployModal.reason.trim()),
  ),
);

async function confirmDeploy() {
  if (!deployModal.targetVersion) {
    deployModal.error = "请选择目标版本";
    return;
  }
  deployModal.busy = true;
  deployModal.error = "";
  try {
    const audit = await assetApi.value.release(
      deployModal.env,
      deployModal.action,
      {
        targetVersion: deployModal.targetVersion,
        force: deployModal.force,
        reason: deployModal.reason.trim(),
        evalRunId: deployModal.evalRunId.trim() || undefined,
      },
    );
    deployModal.open = false;
    await loadAll();
    emit("updated");
    emit(
      "toast",
      `${envLabel(deployModal.env)}已${deployModal.action === "rollback" ? "回滚" : "切换"}至 v${deployModal.targetVersion}（${audit.status}）`,
    );
  } catch (e) {
    if (e instanceof ApiError && e.code === "ReleaseOutcomeUnknown") {
      deployModal.open = false;
      actionError.value = describe(e);
      await loadAll();
    } else {
      deployModal.error = describe(e);
    }
  } finally {
    deployModal.busy = false;
  }
}

function canRollbackEnv(env: Environment): boolean {
  const cur = aliasMap.value[env].versionNumber;
  if (!cur) return false;
  if (env === "production" && props.asset.prodRequireEval) {
    return audits.value.some(
      (a) =>
        a.alias === "production" &&
        a.status === "succeeded" &&
        a.toVersion !== cur,
    );
  }
  return versions.value.some((v) => v.number !== cur);
}

// Resolve Unknown Audit Modal
function openResolveModal(audit: Audit) {
  resolveModal.audit = audit;
  resolveModal.resolvedStatus = "succeeded";
  resolveModal.reason = "";
  resolveModal.toAliasRevision = "";
  resolveModal.error = "";
  resolveModal.open = true;
}

async function confirmResolveAudit() {
  if (!resolveModal.audit) return;
  if (!resolveModal.reason.trim()) {
    resolveModal.error = "请填写人工核实依据";
    return;
  }
  resolveModal.busy = true;
  resolveModal.error = "";
  try {
    await assetApi.value.resolveAudit(resolveModal.audit.id, {
      resolvedStatus: resolveModal.resolvedStatus,
      reason: resolveModal.reason.trim(),
      toAliasRevision: resolveModal.toAliasRevision.trim()
        ? Number(resolveModal.toAliasRevision)
        : undefined,
    });
    resolveModal.open = false;
    await loadAll();
    emit("updated");
    emit("toast", "已解除未知发布锁定");
  } catch (e) {
    resolveModal.error = describe(e);
  } finally {
    resolveModal.busy = false;
  }
}

// Settings toggles & Metadata
async function toggleProtection(
  field: "prodRequireAdmin" | "prodRequireEval",
  val: boolean,
) {
  actionError.value = "";
  try {
    await assetApi.value.update({ [field]: val });
    emit("updated");
    emit("toast", "已更新上线保护设置");
  } catch (e) {
    actionError.value = describe(e);
  }
}

async function handleEditMetadata(payload: NewAsset | Partial<Metadata>) {
  await assetApi.value.update(payload as Partial<Metadata>);
  emit("updated");
  emit("toast", "已更新 Prompt 属性");
}

async function confirmArchive() {
  archiveModal.busy = true;
  archiveModal.error = "";
  try {
    const archived = await assetApi.value.archive();
    archiveModal.open = false;
    emit("archived", archived);
    emit("updated");
    emit("toast", `已归档 ${props.asset.name}`);
  } catch (e) {
    archiveModal.error = describe(e);
  } finally {
    archiveModal.busy = false;
  }
}

// Agent Rollout submit
async function submitAgentRollout() {
  if (!rolloutForm.agentID.trim()) {
    rolloutForm.error = "请填写 Agent ID";
    return;
  }
  let defaults: Record<string, unknown> | undefined;
  if (rolloutForm.action === "agent_canary_start") {
    const raw = rolloutForm.promptDefaults.trim();
    if (raw) {
      try {
        defaults = parseJsonObject(raw, "Prompt 默认值");
      } catch (e) {
        rolloutForm.error = describe(e);
        return;
      }
    }
  }
  rolloutForm.busy = true;
  rolloutForm.error = "";
  try {
    const resp = await assetApi.value.agentRollout({
      agentID: rolloutForm.agentID.trim(),
      action: rolloutForm.action,
      expectedRolloutRevision: Number(rolloutForm.expectedRolloutRevision) || 0,
      targetVersion:
        rolloutForm.action === "agent_canary_start"
          ? Number(rolloutForm.targetVersion) || selectedVerNum.value || 1
          : undefined,
      subAgentName: rolloutForm.subAgentName.trim() || undefined,
      promptDefaults: defaults,
      canaryWeight:
        rolloutForm.action === "agent_canary_start" ||
        rolloutForm.action === "agent_canary_adjust"
          ? Number(rolloutForm.canaryWeight)
          : 0,
      forceMigrateActiveSessions:
        rolloutForm.action === "agent_canary_rollback"
          ? rolloutForm.forceMigrateActiveSessions
          : undefined,
      reason: rolloutForm.reason.trim() || undefined,
      evalRunId: rolloutForm.evalRunId.trim() || undefined,
    });
    lastRollout.value = resp;
    if (resp.agent) {
      rolloutForm.expectedRolloutRevision = resp.agent.rolloutRevision;
    }
    if (rolloutForm.action === "agent_canary_start") {
      rolloutForm.promptDefaults = "";
    }
    await loadAudits();
    emit("toast", `Agent 灰度操作已提交（${resp.audit.action}）`);
  } catch (e) {
    rolloutForm.error = describe(e);
  } finally {
    rolloutForm.busy = false;
  }
}

async function openEvalDetail(evalID: string) {
  evalDetailModal.open = true;
  evalDetailModal.loading = true;
  evalDetailModal.run = null;
  try {
    evalDetailModal.run = await assetApi.value.getEvalRun(evalID);
  } catch (e) {
    actionError.value = describe(e);
    evalDetailModal.open = false;
  } finally {
    evalDetailModal.loading = false;
  }
}

function copyText(text: string, msg = "已复制到剪贴板") {
  navigator.clipboard?.writeText(text).catch(() => {});
  emit("toast", msg);
}

const integrationCode = computed(() => {
  const a = props.asset;
  const ver = selectedVersion.value;
  if (codeModal.lang === "curl") {
    return [
      `curl -X POST "$PROMPT_STUDIO_URL/v1/prompts/${a.id}/resolve" \\`,
      `  -H "Authorization: Bearer $TOKEN" \\`,
      `  -H "x-forge-tenant-id: ${a.tenantID}" \\`,
      ...(a.projectID ? [`  -H "x-forge-project-id: ${a.projectID}" \\`] : []),
      `  -H "Content-Type: application/json" \\`,
      `  -d '{"alias":"production"}'`,
    ].join("\n");
  }
  return [
    `// Go SDK (sdk/go/promptv1)`,
    `client, _ := promptv1.NewClient(promptv1.Config{Endpoint: endpoint})`,
    `rendered, err := client.ResolveAndRender(ctx, promptv1.ResolveAndRenderInput{`,
    `    TenantID:  "${a.tenantID}",`,
    ...(a.projectID ? [`    ProjectID: "${a.projectID}",`] : []),
    `    AssetID:   "${a.id}",`,
    `    Alias:     "production", // 或 Version: ${ver?.number ?? 1}`,
    `    Variables: map[string]any{},`,
    `})`,
    ``,
    `// Artifact URI:`,
    `// ${ver?.versionURI ?? a.artifactURI}`,
  ].join("\n");
});

watch(
  () => props.asset.id,
  () => {
    versionCache.value = {};
    selectedVerNum.value = null;
    lastRollout.value = null;
    loadAll();
  },
  { immediate: true },
);

watch(aliasFilter, () => loadAudits());
</script>

<template>
  <!-- Topbar -->
  <div class="topbar">
    <div class="row" style="min-width: 0">
      <button type="button" class="btn btn-ghost btn-sm" @click="emit('back')">
        ← Prompts
      </button>
      <h1 style="margin: 0; font-size: 15px; font-weight: 650">
        {{ asset.name }}
      </h1>
      <span
        class="pill"
        :class="asset.promptType === 'chat' ? 'pill-blue' : 'pill-gray'"
      >
        {{ asset.promptType === "chat" ? "Chat · 对话" : "Text · Agent" }}
      </span>
      <span v-if="asset.archivedAt" class="pill pill-red">已归档</span>
      <span v-if="asset.prodRequireEval" class="pill pill-amber">
        生产需评测
      </span>
    </div>

    <div class="row">
      <button type="button" class="btn btn-sm" @click="codeModal.open = true">
        &lt;/&gt; 接入代码
      </button>
      <button
        v-if="versions.length >= 2"
        type="button"
        class="btn btn-sm"
        @click="toggleDiff"
      >
        {{ showDiff ? "收起对比" : "与基线对比" }}
      </button>
      <button type="button" class="btn btn-sm" @click="emit('openPlayground')">
        ▶ 在 Playground 调试
      </button>
      <button
        type="button"
        class="btn btn-dark btn-sm"
        :disabled="!versions.length || Boolean(asset.archivedAt)"
        @click="openDeployModal('production', 'promote')"
      >
        上线 / 切换环境
      </button>
    </div>
  </div>

  <!-- 2-Pane Detail Layout -->
  <div class="detail-grid">
    <!-- Left Version Timeline Sidebar -->
    <aside class="ver-sidebar">
      <div class="between" style="padding: 6px 10px 10px">
        <span class="xs fw6 muted">版本历史</span>
        <span class="xs muted">{{ versions.length }} 个版本</span>
      </div>

      <div v-if="!versions.length" class="xs muted" style="padding: 10px">
        尚未发布不可变版本。请点击右上角「在 Playground 调试」并发布 v1。
      </div>

      <div
        v-for="v in versions"
        :key="v.versionID"
        class="ver-item"
        :class="{ active: selectedVerNum === v.number }"
        @click="selectVersion(v.number)"
      >
        <div class="between">
          <span class="fw6 mono">v{{ v.number }}</span>
          <span class="xs muted">{{ formatShortTime(v.publishedAt) }}</span>
        </div>
        <div
          v-if="envsForVersion(v.number).length"
          class="row"
          style="flex-wrap: wrap; gap: 4px; margin-top: 5px"
        >
          <span
            v-for="e in envsForVersion(v.number)"
            :key="e.alias"
            class="pill"
            :class="envPillClass(e.alias)"
          >
            {{ envLabel(e.alias) }}
          </span>
        </div>
        <div class="xs muted" style="margin-top: 5px">
          {{ v.commitMessage || "无提交说明" }}
        </div>
        <div class="ver-hover-act" @click.stop>
          <button
            type="button"
            class="btn btn-xs"
            @click="openDeployModal('production', 'promote')"
          >
            切换环境
          </button>
          <button
            type="button"
            class="btn btn-xs"
            @click="emit('openEvals', v.number)"
          >
            去评测
          </button>
        </div>
      </div>
    </aside>

    <!-- Right Main Content -->
    <section class="detail-main">
      <div v-if="actionError" class="alert alert-red" role="alert">
        {{ actionError }}
      </div>

      <!-- Unknown Audit Lock Banner -->
      <div v-for="ua in unknownAudits" :key="ua.id" class="unknown-bar">
        <div class="small">
          <strong>{{ envLabel(ua.alias) }} 发布结果未知（已锁定）</strong>：v{{
            ua.fromVersion ?? "—"
          }}
          → v{{ ua.toVersion }}，需人工核实远端状态后解除。
        </div>
        <button
          type="button"
          class="btn btn-sm btn-danger"
          @click="openResolveModal(ua)"
        >
          处理未知结果
        </button>
      </div>

      <!-- Version Diff Panel -->
      <div
        v-if="showDiff && selectedVersion"
        class="card"
        style="padding: 14px"
      >
        <div class="between" style="margin-bottom: 10px; flex-wrap: wrap">
          <div class="row">
            <span class="small fw6">版本内容对比</span>
            <select
              class="select"
              aria-label="对比基线版本"
              style="height: 28px; padding: 2px 8px"
              :value="diffBaseline ?? ''"
              @change="
                onChangeDiffBaseline(($event.target as HTMLSelectElement).value)
              "
            >
              <option v-for="v in versions" :key="v.number" :value="v.number">
                基线 v{{ v.number }}
                {{
                  prodAlias?.versionNumber === v.number ? "（当前生产）" : ""
                }}
              </option>
            </select>
            <span class="xs muted"
              >→ 当前查看 v{{ selectedVersion.number }}</span
            >
          </div>
          <div class="seg">
            <button
              type="button"
              class="seg-btn"
              :class="{ active: diffMode === 'side-by-side' }"
              @click="diffMode = 'side-by-side'"
            >
              并排
            </button>
            <button
              type="button"
              class="seg-btn"
              :class="{ active: diffMode === 'line-by-line' }"
              @click="diffMode = 'line-by-line'"
            >
              统一
            </button>
          </div>
        </div>
        <div class="diff-wrap diff" v-html="diffHtmlContent" />
      </div>

      <!-- Prototype Version Header + Right-Aligned Segment Tabs -->
      <div class="between" style="align-items: flex-start; flex-wrap: wrap">
        <div class="col" style="gap: 4px">
          <div class="row" style="gap: 8px; flex-wrap: wrap">
            <span style="font-size: 18px; font-weight: 700" class="mono">
              {{ selectedVersion ? `v${selectedVersion.number}` : asset.name }}
            </span>
            <span
              v-for="e in selectedVersion
                ? envsForVersion(selectedVersion.number)
                : []"
              :key="e.alias"
              class="pill"
              :class="envPillClass(e.alias)"
            >
              当前{{ envLabel(e.alias) }}
            </span>
            <span v-if="selectedVersion" class="xs muted">
              发布于 {{ formatShortTime(selectedVersion.publishedAt) }}
            </span>
          </div>
          <div v-if="selectedVersion" class="small muted">
            {{
              selectedVersion.kind === "prompt"
                ? selectedVersion.promptPayload.commitMessage || "无提交说明"
                : selectedVersion.snippetPayload.commitMessage || "无提交说明"
            }}
          </div>
        </div>

        <div class="seg" role="tablist">
          <button
            type="button"
            class="seg-btn"
            :class="{ active: activeTab === 'content' }"
            @click="activeTab = 'content'"
          >
            指令内容
          </button>
          <button
            type="button"
            class="seg-btn"
            :class="{ active: activeTab === 'metrics' }"
            @click="activeTab = 'metrics'"
          >
            效果与灰度
          </button>
          <button
            type="button"
            class="seg-btn"
            :class="{ active: activeTab === 'history' }"
            @click="activeTab = 'history'"
          >
            发布记录与设置
          </button>
        </div>
      </div>

      <!-- Tab 1: Instruction Content (Prototype Exact) -->
      <template v-if="activeTab === 'content'">
        <div v-if="!selectedVersion" class="card" style="padding: 20px">
          <div class="small muted">暂无已发布版本可查看。</div>
        </div>
        <template v-else-if="selectedVersion.kind === 'prompt'">
          <div class="card" style="overflow: hidden">
            <div
              class="between"
              style="
                padding: 11px 16px;
                border-bottom: 1px solid var(--border);
                background: var(--bg);
              "
            >
              <div class="row" style="gap: 12px">
                <span class="small fw6">
                  {{
                    selectedVersion.promptPayload.promptType === "chat"
                      ? "对话消息原文"
                      : "模板原文"
                  }}
                </span>
                <label class="row xs muted" style="cursor: pointer">
                  <input v-model="showExpanded" type="checkbox" />
                  <span>展开引用的公共片段</span>
                </label>
              </div>
              <button
                type="button"
                class="btn btn-xs"
                @click="
                  copyText(versionTextForDiff(selectedVersion, showExpanded))
                "
              >
                复制
              </button>
            </div>
            <pre
              style="
                margin: 0;
                padding: 16px 18px;
                white-space: pre-wrap;
                word-break: break-word;
                font-family: var(--mono);
                font-size: 13px;
                line-height: 1.75;
                color: var(--text);
              "
              >{{ versionTextForDiff(selectedVersion, showExpanded) }}</pre
            >
          </div>

          <div class="grid-2">
            <!-- Variables Key-Value Card (Prototype Clean) -->
            <div class="card" style="padding: 14px 16px">
              <div class="xs muted fw6" style="margin-bottom: 10px">
                输入变量
              </div>
              <div v-if="schemaVars.length" class="col" style="gap: 8px">
                <div
                  v-for="v in schemaVars"
                  :key="v.name"
                  class="between"
                  style="padding: 3px 0"
                >
                  <span class="mono small fw6">
                    {{ v.name }}
                    <span v-if="v.required" style="color: var(--red)">*</span>
                  </span>
                  <span class="xs muted">
                    {{ v.type
                    }}{{
                      v.enumValues?.length
                        ? ` (${v.enumValues.join("/")})`
                        : v.defaultValue !== undefined
                          ? ` · 默认 ${v.defaultValue}`
                          : ""
                    }}
                  </span>
                </div>
              </div>
              <div v-else class="xs muted">此版本未定义输入变量。</div>
            </div>

            <!-- Referenced Snippets & Recommended Params Card (Prototype Clean) -->
            <div class="card" style="padding: 14px 16px">
              <div class="xs muted fw6" style="margin-bottom: 10px">
                引用片段 &amp; 推荐参数
              </div>
              <div
                v-if="
                  selectedVersion.promptPayload.snippets &&
                  Object.keys(selectedVersion.promptPayload.snippets).length
                "
                class="chip-bar"
                style="margin-bottom: 12px"
              >
                <span
                  v-for="(refObj, alias) in selectedVersion.promptPayload
                    .snippets"
                  :key="alias"
                  class="snip-chip"
                  style="cursor: default"
                  :title="`${alias}: ${refObj.artifactURI}`"
                >
                  ❖
                  {{ snippetDisplayFor(String(alias), refObj.artifactURI).name
                  }}<template
                    v-if="
                      snippetDisplayFor(String(alias), refObj.artifactURI)
                        .ver !== null
                    "
                  >
                    v{{
                      snippetDisplayFor(String(alias), refObj.artifactURI).ver
                    }}</template
                  >
                </span>
              </div>
              <div v-else class="xs muted" style="margin-bottom: 10px">
                未引用公共片段。
              </div>

              <div class="xs muted">
                <template
                  v-if="
                    selectedVersion.promptPayload.recommendedModel &&
                    Object.keys(selectedVersion.promptPayload.recommendedModel)
                      .length
                  "
                >
                  推荐参数：{{
                    Object.entries(
                      selectedVersion.promptPayload.recommendedModel,
                    )
                      .map(([k, val]) => `${k} ${val}`)
                      .join(" · ")
                  }}
                </template>
                <template v-else>推荐参数：使用运行时默认配置</template>
              </div>
              <div
                v-if="selectedVersion.promptPayload.promptType === 'text'"
                class="xs muted"
                style="margin-top: 4px"
              >
                注：Agent 运行以自身模型配置为准
              </div>
            </div>
          </div>

          <div
            v-if="selectedVersion.promptPayload.outputSchema"
            class="card"
            style="padding: 14px 16px"
          >
            <div class="small fw6" style="margin-bottom: 8px">
              结构化输出（Output Schema）
            </div>
            <pre
              class="code-block"
              style="
                background: var(--bg);
                color: var(--text);
                border: 1px solid var(--border);
              "
              >{{
                JSON.stringify(
                  selectedVersion.promptPayload.outputSchema,
                  null,
                  2,
                )
              }}</pre
            >
          </div>
        </template>
      </template>

      <!-- Tab 2: Metrics, Evals & Agent Canary Rollout -->
      <template v-else-if="activeTab === 'metrics'">
        <!-- KPI Row -->
        <div class="grid-3">
          <div class="card" style="padding: 14px 16px">
            <div class="xs muted">线上成功率（指标汇总）</div>
            <div style="font-size: 22px; font-weight: 700; margin-top: 4px">
              {{
                metricsSummary
                  ? `${metricsSummary.successRate.toFixed(1)}%`
                  : "暂无数据"
              }}
            </div>
            <div class="xs muted">
              {{
                metricsSummary
                  ? `累计 ${metricsSummary.runs} 次运行`
                  : "Agent 产生运行数据后自动统计"
              }}
            </div>
          </div>
          <div class="card" style="padding: 14px 16px">
            <div class="xs muted">累计 Token 与花费</div>
            <div style="font-size: 22px; font-weight: 700; margin-top: 4px">
              {{
                metricsSummary
                  ? `$${metricsSummary.cost.toFixed(6)}`
                  : "暂无数据"
              }}
            </div>
            <div class="xs muted">
              {{
                metricsSummary
                  ? `${metricsSummary.tokens} tokens`
                  : "按 Agent 版本与灰度桶聚合"
              }}
            </div>
          </div>
          <div class="card" style="padding: 14px 16px">
            <div class="xs muted">
              当前版本（v{{ selectedVerNum ?? "—" }}）评测
            </div>
            <div style="font-size: 22px; font-weight: 700; margin-top: 4px">
              {{
                versionEvals.length
                  ? `${(versionEvals[0].summary.passRate * 100).toFixed(0)}% · ${versionEvals[0].status}`
                  : "未评测"
              }}
            </div>
            <div class="xs">
              <button
                type="button"
                class="btn btn-ghost btn-xs"
                style="padding: 0; color: var(--accent)"
                @click="emit('openEvals', selectedVerNum ?? undefined)"
              >
                前往 Golden Set 评测 →
              </button>
            </div>
          </div>
        </div>

        <!-- Golden Set Eval History for Selected Version -->
        <div class="card" style="overflow: hidden">
          <div
            class="between"
            style="padding: 12px 16px; border-bottom: 1px solid var(--border)"
          >
            <span class="small fw6">
              v{{ selectedVerNum ?? "—" }} 评测记录（{{ versionEvals.length }}）
            </span>
            <button
              type="button"
              class="btn btn-xs btn-dark"
              @click="emit('openEvals', selectedVerNum ?? undefined)"
            >
              运行 Golden Set
            </button>
          </div>
          <table v-if="versionEvals.length">
            <thead>
              <tr>
                <th>Run ID</th>
                <th>状态</th>
                <th>通过率</th>
                <th>模型</th>
                <th>时间</th>
                <th style="text-align: right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="run in versionEvals" :key="run.id">
                <td class="mono xs">{{ run.id }}</td>
                <td>
                  <span
                    class="pill"
                    :class="
                      run.status === 'passed'
                        ? 'pill-green'
                        : run.status === 'running'
                          ? 'pill-blue'
                          : 'pill-red'
                    "
                  >
                    {{ run.status }}
                  </span>
                </td>
                <td class="small">
                  {{ run.summary.passedCount }}/{{
                    run.summary.passedCount +
                    run.summary.failedCount +
                    run.summary.errorCount
                  }}
                  ({{ (run.summary.passRate * 100).toFixed(0) }}%)
                </td>
                <td class="mono xs">{{ run.summary.model || "—" }}</td>
                <td class="xs muted">{{ formatShortTime(run.createdAt) }}</td>
                <td style="text-align: right">
                  <button
                    type="button"
                    class="btn btn-xs"
                    @click="openEvalDetail(run.id)"
                  >
                    查看明细
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
          <div v-else class="small muted" style="padding: 14px 16px">
            该版本暂无评测记录。
          </div>
        </div>

        <!-- Agent Canary Rollout Control (Text Prompts) -->
        <section
          v-if="asset.promptType === 'text'"
          aria-label="Agent 灰度发布"
          class="card"
          style="padding: 16px"
        >
          <div class="between" style="margin-bottom: 12px">
            <div>
              <div class="small fw6">Agent 灰度发布（Canary Rollout）</div>
              <div class="xs muted">
                直接编排 Agentic Kit 灰度分流、晋升全量或回滚会话迁移
              </div>
            </div>
            <div v-if="lastRollout?.agent" class="row">
              <span class="pill pill-amber">
                {{ lastRollout.agent.id }} · r{{
                  lastRollout.agent.rolloutRevision
                }}
              </span>
              <span class="pill pill-gray">
                主版本 v{{ lastRollout.agent.publishedVersion }}
              </span>
              <span class="pill pill-blue">
                灰度 {{ lastRollout.agent.canaryWeight }}%
              </span>
              <span
                v-if="
                  lastRollout.migratedSessions !== undefined &&
                  lastRollout.migratedSessions !== null
                "
                class="pill pill-green"
              >
                已迁移 {{ lastRollout.migratedSessions }} 个会话
              </span>
            </div>
          </div>

          <div
            v-if="rolloutForm.error"
            class="alert alert-red"
            role="alert"
            style="margin-bottom: 12px"
          >
            {{ rolloutForm.error }}
          </div>

          <div class="grid-3" style="margin-bottom: 10px">
            <div class="col">
              <label class="xs fw6" for="ar-agent">Agent ID</label>
              <input
                id="ar-agent"
                v-model="rolloutForm.agentID"
                class="input mono"
                placeholder="例如 support"
              />
            </div>
            <div class="col">
              <label class="xs fw6" for="ar-action">灰度操作</label>
              <select
                id="ar-action"
                v-model="rolloutForm.action"
                class="select"
              >
                <option value="agent_canary_start">开启灰度 (start)</option>
                <option value="agent_canary_adjust">调整权重 (adjust)</option>
                <option value="agent_canary_promote">全量晋升 (promote)</option>
                <option value="agent_canary_rollback">
                  回滚灰度 (rollback)
                </option>
              </select>
            </div>
            <div class="col">
              <label class="xs fw6" for="ar-rev">预期灰度修订号</label>
              <input
                id="ar-rev"
                v-model.number="rolloutForm.expectedRolloutRevision"
                type="number"
                class="input mono"
              />
            </div>
          </div>

          <div class="grid-3" style="margin-bottom: 10px">
            <div v-if="rolloutForm.action === 'agent_canary_start'" class="col">
              <label class="xs fw6" for="ar-ver">目标 Prompt 版本</label>
              <select
                id="ar-ver"
                v-model.number="rolloutForm.targetVersion"
                class="select"
              >
                <option v-for="v in versions" :key="v.number" :value="v.number">
                  v{{ v.number }}
                </option>
              </select>
            </div>

            <div
              v-if="
                rolloutForm.action === 'agent_canary_start' ||
                rolloutForm.action === 'agent_canary_adjust'
              "
              class="col"
            >
              <label class="xs fw6" for="ar-weight">灰度权重（%）</label>
              <input
                id="ar-weight"
                v-model.number="rolloutForm.canaryWeight"
                type="number"
                min="1"
                max="100"
                class="input mono"
              />
            </div>

            <div class="col">
              <label class="xs fw6" for="ar-reason">灰度原因</label>
              <input
                id="ar-reason"
                v-model="rolloutForm.reason"
                class="input"
                placeholder="可选操作说明"
              />
            </div>
          </div>

          <div
            v-if="rolloutForm.action === 'agent_canary_start'"
            class="grid-2"
            style="margin-bottom: 10px"
          >
            <div class="col">
              <label class="xs fw6" for="ar-defaults">
                Prompt 默认值（可选）
              </label>
              <input
                id="ar-defaults"
                v-model="rolloutForm.promptDefaults"
                class="input mono"
                placeholder="留空继承当前默认值；填 {} 清空；或填 JSON 对象"
              />
            </div>
            <div class="col">
              <label class="xs fw6" for="ar-sub">子 Agent 名称（可选）</label>
              <input
                id="ar-sub"
                v-model="rolloutForm.subAgentName"
                class="input mono"
                placeholder="仅挂载在子 Agent 时填写"
              />
            </div>
          </div>

          <div class="between" style="margin-top: 6px">
            <label
              v-if="rolloutForm.action === 'agent_canary_rollback'"
              class="row small"
              style="cursor: pointer"
            >
              <input
                v-model="rolloutForm.forceMigrateActiveSessions"
                type="checkbox"
              />
              <span>强制迁移正在进行中的灰度会话</span>
            </label>
            <span v-else class="xs muted">
              开启或调权时将执行 CAS 修订校验与审计留痕。
            </span>
            <button
              type="button"
              class="btn btn-dark btn-sm"
              :disabled="rolloutForm.busy"
              @click="submitAgentRollout"
            >
              {{ rolloutForm.busy ? "提交中..." : "提交灰度操作" }}
            </button>
          </div>
        </section>

        <!-- Real Prompt Metrics Table -->
        <div class="card" style="overflow: hidden">
          <div
            class="between"
            style="padding: 12px 16px; border-bottom: 1px solid var(--border)"
          >
            <span class="small fw6">运行指标对比</span>
            <div class="row">
              <input
                v-model="metricsAgentFilter"
                aria-label="筛选 Agent ID"
                class="input mono"
                style="height: 28px; width: 160px"
                placeholder="筛选 Agent ID"
              />
              <button type="button" class="btn btn-xs" @click="loadMetrics">
                刷新
              </button>
            </div>
          </div>
          <table
            v-if="metricsResp && metricsResp.items.length"
            aria-label="运行指标对比"
          >
            <thead>
              <tr>
                <th>Prompt 版本</th>
                <th>Agent</th>
                <th>分流桶</th>
                <th>运行数</th>
                <th>成功率</th>
                <th>P50 / P95 (ms)</th>
                <th>Tokens</th>
                <th>花费 (USD)</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="(g, idx) in metricsResp.items" :key="idx">
                <td class="mono small">v{{ g.promptVersion }}</td>
                <td class="mono small">
                  {{ g.agentID }}
                  <span class="xs muted">v{{ g.agentVersion }}</span>
                </td>
                <td>
                  <span
                    class="pill"
                    :class="
                      g.routingBucket === 'canary' ? 'pill-amber' : 'pill-gray'
                    "
                  >
                    {{ g.routingBucket }}
                  </span>
                </td>
                <td class="small">{{ g.runCount }}</td>
                <td class="small">{{ (g.successRate * 100).toFixed(1) }}%</td>
                <td class="mono xs">
                  {{ g.p50DurationMs.toFixed(1) }} /
                  {{ g.p95DurationMs.toFixed(1) }}
                </td>
                <td class="mono xs">{{ g.totalTokens }}</td>
                <td class="mono xs">{{ g.totalCostUSD.toFixed(6) }}</td>
              </tr>
            </tbody>
          </table>
          <div v-else class="small muted" style="padding: 14px 16px">
            当前时间窗内暂无 Agent 运行指标。
          </div>
        </div>
      </template>

      <!-- Tab 3: Releases, Protection Settings & Audit Log -->
      <template v-else>
        <!-- Environment Cards -->
        <div class="grid-3">
          <section
            v-for="env in ['staging', 'preview', 'production'] as Environment[]"
            :key="env"
            :aria-label="env"
            class="card"
            style="padding: 14px 16px"
          >
            <div class="between">
              <span class="pill" :class="envPillClass(env)">
                {{ envLabel(env) }} ({{ env }})
              </span>
              <span
                v-if="env === 'production' && asset.prodRequireEval"
                class="pill pill-amber"
              >
                需通过评测
              </span>
            </div>
            <div style="font-size: 20px; font-weight: 700; margin: 8px 0 4px">
              {{
                aliasMap[env].versionNumber
                  ? `v${aliasMap[env].versionNumber}`
                  : "未上线"
              }}
            </div>
            <div class="xs muted" style="margin-bottom: 10px">
              rev {{ aliasMap[env].revision }} ·
              {{ formatShortTime(aliasMap[env].updatedAt) }}
            </div>
            <div class="row">
              <button
                type="button"
                class="btn btn-xs btn-dark primary"
                :disabled="!versions.length || Boolean(asset.archivedAt)"
                @click="openDeployModal(env, 'promote')"
              >
                提升版本
              </button>
              <button
                type="button"
                class="btn btn-xs"
                :disabled="!canRollbackEnv(env) || Boolean(asset.archivedAt)"
                @click="openDeployModal(env, 'rollback')"
              >
                回滚
              </button>
            </div>
          </section>
        </div>

        <!-- Protection Settings (Prototype Exact) -->
        <div class="card" style="padding: 16px">
          <div class="between" style="margin-bottom: 8px">
            <span class="fw6 small">上线保护与资产设置</span>
            <div class="row">
              <button
                type="button"
                class="btn btn-xs"
                :disabled="Boolean(asset.archivedAt)"
                @click="editModalOpen = true"
              >
                编辑资产
              </button>
              <button
                type="button"
                class="btn btn-xs btn-danger-soft"
                :disabled="Boolean(asset.archivedAt)"
                @click="
                  archiveModal.error = '';
                  archiveModal.open = true;
                "
              >
                归档
              </button>
            </div>
          </div>

          <label
            class="between"
            style="
              padding: 10px 0;
              border-bottom: 1px solid var(--border);
              cursor: pointer;
            "
          >
            <div>
              <div class="small fw6">更新生产环境需要管理员确认</div>
              <div class="xs muted">
                开启后，只有具备管理员权限的成员可以把版本推到「生产」或执行回滚
              </div>
            </div>
            <input
              type="checkbox"
              aria-label="更新生产环境需要管理员确认"
              :checked="asset.prodRequireAdmin"
              :disabled="Boolean(asset.archivedAt)"
              @change="
                toggleProtection(
                  'prodRequireAdmin',
                  ($event.target as HTMLInputElement).checked,
                )
              "
            />
          </label>

          <label class="between" style="padding: 10px 0 2px; cursor: pointer">
            <div>
              <div class="small fw6">生产提升需要通过评测</div>
              <div class="xs muted">
                开启后，版本必须具备已通过的 Golden Set
                评测记录才能提升到生产环境
              </div>
            </div>
            <input
              type="checkbox"
              aria-label="生产提升需要通过评测"
              :checked="asset.prodRequireEval"
              :disabled="Boolean(asset.archivedAt)"
              @change="
                toggleProtection(
                  'prodRequireEval',
                  ($event.target as HTMLInputElement).checked,
                )
              "
            />
          </label>
        </div>

        <!-- Release Audit Table -->
        <div class="card" style="overflow: hidden">
          <div
            class="between"
            style="padding: 12px 16px; border-bottom: 1px solid var(--border)"
          >
            <span class="small fw6">发布与回滚记录（{{ audits.length }}）</span>
            <div class="row">
              <select
                v-model="aliasFilter"
                aria-label="筛选环境"
                class="select"
                style="height: 28px; padding: 2px 8px"
              >
                <option value="">全部环境</option>
                <option value="production">production</option>
                <option value="staging">staging</option>
                <option value="preview">preview</option>
              </select>
              <button type="button" class="btn btn-xs" @click="loadAll">
                刷新
              </button>
            </div>
          </div>
          <table v-if="audits.length">
            <thead>
              <tr>
                <th>时间</th>
                <th>环境 / Agent</th>
                <th>操作</th>
                <th>版本变更</th>
                <th>状态</th>
                <th>原因 / 评测 ID</th>
                <th style="text-align: right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="a in audits" :key="a.id">
                <td class="xs muted">{{ formatShortTime(a.createdAt) }}</td>
                <td>
                  <span class="pill" :class="envPillClass(a.alias)">
                    {{ envLabel(a.alias) }}
                  </span>
                </td>
                <td class="mono xs">{{ a.action }}</td>
                <td class="mono small">
                  v{{ a.fromVersion ?? "—" }} → v{{ a.toVersion }}
                </td>
                <td>
                  <span
                    class="pill"
                    :class="
                      a.status === 'succeeded'
                        ? 'pill-green'
                        : a.status === 'unknown' || a.status === 'failed'
                          ? 'pill-red'
                          : 'pill-amber'
                    "
                  >
                    {{ a.status }}
                  </span>
                </td>
                <td class="xs">
                  <div>{{ a.resolutionReason || a.reason || "—" }}</div>
                  <div v-if="a.evalRunId" class="mono muted">
                    {{ a.evalRunId }}
                  </div>
                </td>
                <td style="text-align: right">
                  <button
                    v-if="a.status === 'unknown'"
                    type="button"
                    class="btn btn-xs btn-danger"
                    @click="openResolveModal(a)"
                  >
                    处理未知结果
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
          <div v-else class="small muted" style="padding: 14px 16px">
            暂无发布审计记录。
          </div>
        </div>
      </template>
    </section>
  </div>

  <!-- Pre-Check Deploy / Rollback Modal -->
  <Modal
    :open="deployModal.open"
    :title="
      deployModal.action === 'rollback' ? '回滚环境版本' : '上线 / 切换环境'
    "
    @close="deployModal.open = false"
  >
    <div v-if="deployModal.error" class="alert alert-red" role="alert">
      {{ deployModal.error }}
    </div>

    <div class="col">
      <div class="small fw6">目标环境</div>
      <div class="grid-3">
        <button
          v-for="env in ['staging', 'preview', 'production'] as Environment[]"
          :key="env"
          type="button"
          class="opt-card"
          :class="{ selected: deployModal.env === env }"
          @click="onSelectDeployEnv(env)"
        >
          <div class="fw6 small">{{ envLabel(env) }}</div>
          <div class="xs muted" style="margin-top: 2px">
            当前：{{
              aliasMap[env].versionNumber
                ? `v${aliasMap[env].versionNumber}`
                : "未上线"
            }}
          </div>
        </button>
      </div>
    </div>

    <div class="grid-2">
      <div class="col">
        <label class="small fw6" for="dep-act">操作类型</label>
        <select
          id="dep-act"
          class="select"
          :value="deployModal.action"
          @change="
            onSelectDeployAction(
              ($event.target as HTMLSelectElement).value as Action,
            )
          "
        >
          <option value="promote">提升版本 (promote)</option>
          <option value="rollback">回滚 (rollback)</option>
        </select>
      </div>
      <div class="col">
        <label class="small fw6" for="dep-ver">目标版本</label>
        <select
          id="dep-ver"
          v-model.number="deployModal.targetVersion"
          aria-label="目标版本"
          class="select"
          @change="runCompatibilityCheck"
        >
          <option
            v-for="v in deployVersionOptions"
            :key="v.number"
            :value="v.number"
          >
            v{{ v.number }}
            {{ v.commitMessage ? `· ${v.commitMessage}` : "" }}
          </option>
        </select>
      </div>
    </div>

    <!-- Live Compatibility Pre-check -->
    <div v-if="deployModal.checking" class="alert alert-blue">
      正在执行兼容性预检...
    </div>
    <div
      v-else-if="deployModal.compat"
      class="alert"
      :class="deployModal.compat.compatible ? 'alert-green' : 'alert-red'"
    >
      <div class="fw6">
        v{{ deployModal.compat.currentVersion ?? "—" }} → v{{
          deployModal.compat.targetVersion
        }}
        · {{ deployModal.compat.compatible ? "兼容" : "存在破坏性变更" }}
      </div>
      <div
        v-for="(b, idx) in deployModal.compat.breakingChanges"
        :key="`b-${idx}`"
        class="xs"
      >
        • [{{ b.code }}] {{ b.field }}：{{ b.message }}
      </div>
      <div
        v-for="(w, idx) in deployModal.compat.warnings"
        :key="`w-${idx}`"
        class="xs"
      >
        △ [{{ w.code }}] {{ w.field }}：{{ w.message }}
      </div>
    </div>

    <label
      v-if="deployModal.compat && !deployModal.compat.compatible"
      class="row small"
      style="cursor: pointer"
    >
      <input
        v-model="deployModal.force"
        type="checkbox"
        aria-label="强制切换"
      />
      <span>我已确认下游调用方兼容，强制切换生产/目标环境</span>
    </label>

    <div class="col">
      <label class="small fw6" for="dep-reason">操作原因</label>
      <input
        id="dep-reason"
        v-model="deployModal.reason"
        aria-label="操作原因"
        class="input"
        placeholder="简述本次上线或回滚原因（破坏性变更或回滚必填）"
      />
    </div>

    <template #footer>
      <span class="xs muted">发布操作将记录不可变审计日志</span>
      <div class="row">
        <button type="button" class="btn" @click="deployModal.open = false">
          取消
        </button>
        <button
          type="button"
          class="btn btn-dark"
          :disabled="
            deployModal.busy ||
            deployModal.checking ||
            !deployModal.targetVersion ||
            deployBlockedByCompat
          "
          @click="confirmDeploy"
        >
          {{ deployModal.busy ? "执行中..." : "确认" }}
        </button>
      </div>
    </template>
  </Modal>

  <!-- Resolve Unknown Audit Modal -->
  <Modal
    :open="resolveModal.open"
    title="人工核实未知发布结果"
    @close="resolveModal.open = false"
  >
    <div v-if="resolveModal.error" class="alert alert-red" role="alert">
      {{ resolveModal.error }}
    </div>
    <div class="col">
      <label class="small fw6" for="res-status">核实结果</label>
      <select
        id="res-status"
        v-model="resolveModal.resolvedStatus"
        aria-label="核实结果"
        class="select"
      >
        <option value="succeeded">确认已生效 (succeeded)</option>
        <option value="failed">确认未生效 (failed)</option>
      </select>
    </div>
    <div class="col">
      <label class="small fw6" for="res-reason">处理依据</label>
      <input
        id="res-reason"
        v-model="resolveModal.reason"
        aria-label="处理依据"
        class="input"
        placeholder="例如：已核对 Artifact Store 别名版本"
      />
    </div>
    <div class="col">
      <label class="small fw6" for="res-rev">目标别名修订号（可选）</label>
      <input
        id="res-rev"
        v-model="resolveModal.toAliasRevision"
        class="input mono"
        placeholder="留空由服务端推断"
      />
    </div>
    <template #footer>
      <span />
      <div class="row">
        <button type="button" class="btn" @click="resolveModal.open = false">
          取消
        </button>
        <button
          type="button"
          class="btn btn-dark"
          :disabled="resolveModal.busy"
          @click="confirmResolveAudit"
        >
          确认
        </button>
      </div>
    </template>
  </Modal>

  <!-- Integration Code Modal -->
  <Modal
    :open="codeModal.open"
    title="业务接入代码"
    large
    @close="codeModal.open = false"
  >
    <div class="between">
      <div class="seg">
        <button
          type="button"
          class="seg-btn"
          :class="{ active: codeModal.lang === 'go' }"
          @click="codeModal.lang = 'go'"
        >
          Go SDK
        </button>
        <button
          type="button"
          class="seg-btn"
          :class="{ active: codeModal.lang === 'curl' }"
          @click="codeModal.lang = 'curl'"
        >
          HTTP cURL
        </button>
      </div>
      <button
        type="button"
        class="btn btn-sm"
        @click="copyText(integrationCode)"
      >
        复制代码
      </button>
    </div>
    <pre class="code-block">{{ integrationCode }}</pre>
    <template #footer>
      <span class="xs muted">
        Asset ID: <code>{{ asset.id }}</code>
      </span>
      <button
        type="button"
        class="btn btn-dark"
        @click="codeModal.open = false"
      >
        关闭
      </button>
    </template>
  </Modal>

  <!-- Eval Detail Modal -->
  <Modal
    :open="evalDetailModal.open"
    title="评测明细"
    large
    @close="evalDetailModal.open = false"
  >
    <div v-if="evalDetailModal.loading" class="small muted">
      加载评测明细...
    </div>
    <template v-else-if="evalDetailModal.run">
      <div aria-label="评测明细" class="col" style="gap: 10px">
        <div class="between">
          <code class="xs">{{ evalDetailModal.run.id }}</code>
          <span
            class="pill"
            :class="
              evalDetailModal.run.status === 'passed'
                ? 'pill-green'
                : 'pill-red'
            "
          >
            {{ evalDetailModal.run.status }} ·
            {{ (evalDetailModal.run.summary.passRate * 100).toFixed(0) }}%
          </span>
        </div>
        <table v-if="evalDetailModal.run.summary.results?.length">
          <thead>
            <tr>
              <th>用例</th>
              <th>Grader</th>
              <th>结果</th>
              <th>输出 / 错误</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in evalDetailModal.run.summary.results" :key="r.id">
              <td class="mono xs">{{ r.id }}</td>
              <td class="mono xs">{{ r.grader }}</td>
              <td>
                <span
                  class="pill"
                  :class="r.passed ? 'pill-green' : 'pill-red'"
                >
                  {{ r.passed ? "passed" : "failed" }}
                </span>
              </td>
              <td class="xs">{{ r.error || r.output || "—" }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
    <template #footer>
      <span />
      <button
        type="button"
        class="btn btn-dark"
        @click="evalDetailModal.open = false"
      >
        关闭
      </button>
    </template>
  </Modal>

  <!-- Edit Metadata Modal -->
  <AssetModal
    :open="editModalOpen"
    kind="prompt"
    :asset="asset"
    :submit="handleEditMetadata"
    @close="editModalOpen = false"
  />

  <!-- Archive Confirmation Modal -->
  <Modal
    :open="archiveModal.open"
    title="归档 Prompt"
    @close="archiveModal.open = false"
  >
    <div v-if="archiveModal.error" class="alert alert-red" role="alert">
      {{ archiveModal.error }}
    </div>
    <div class="small">
      确认归档 <strong>{{ asset.name }}</strong>
      吗？归档不可逆，归档后将禁止新建草稿、发布新版本与变更线上环境。
    </div>
    <template #footer>
      <span />
      <div class="row">
        <button type="button" class="btn" @click="archiveModal.open = false">
          取消
        </button>
        <button
          type="button"
          class="btn btn-danger"
          :disabled="archiveModal.busy"
          @click="confirmArchive"
        >
          确认归档
        </button>
      </div>
    </template>
  </Modal>
</template>
