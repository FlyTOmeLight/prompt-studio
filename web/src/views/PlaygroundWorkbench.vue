<script setup lang="ts">
import {
  computed,
  onBeforeUnmount,
  onMounted,
  reactive,
  ref,
  watch,
} from "vue";
import {
  allPages,
  ApiError,
  describe,
  type Client,
  type Scope,
} from "../api/client";
import Modal from "../components/Modal.vue";
import type {
  Alias,
  Asset,
  ChatMessage,
  Draft,
  DraftSummary,
  JsonObject,
  PlaygroundCell,
  PlaygroundTarget,
  PromptSource,
  RenderedMessage,
  RenderResult,
  Version,
  VersionSummary,
} from "../types/prompt";
import {
  buildSnippetVersionURI,
  clonePromptSource,
  coerceValue,
  defaultPromptSource,
  extractPlaceholders,
  extractTemplateTokens,
  parseJsonObject,
  readSchemaVariables,
  removeSchemaVariable,
  slugifySnippetAlias,
  snippetVersionFromURI,
  upsertSchemaVariable,
  type VariableSpec,
} from "../utils/prompt";

const props = defineProps<{
  api: Client;
  tenantApi: Client;
  scope: Scope;
  prompts: Asset[];
  snippets: Asset[];
  activePromptId: string;
  promptAliases: Record<string, Alias[]>;
}>();

const emit = defineEmits<{
  selectPrompt: [id: string];
  openDetail: [id: string];
  createPrompt: [];
  refreshWorkspace: [];
  toast: [message: string];
}>();

const activePrompt = computed(
  () => props.prompts.find((p) => p.id === props.activePromptId) ?? null,
);

const drafts = ref<DraftSummary[]>([]);
const currentDraft = ref<Draft | null>(null);
const versions = ref<VersionSummary[]>([]);
const source = ref<PromptSource>(defaultPromptSource("text"));
const dirty = ref(false);
const loadingAsset = ref(false);
const saving = ref(false);
const conflict409 = ref(false);
const rightView = ref<"output" | "preview">("output");
const compareMode = ref(false);
const showParams = ref(false);
const showOutputSchema = ref(false);
const draftMenuOpen = ref(false);
const attemptedRun = ref(false);

const modelA = ref("");
const modelB = ref("");
const compareTargetA = ref("v_latest");
const compareTargetB = ref("inline");

const varValues = reactive<Record<string, string>>({});
const placeholderValues = reactive<Record<string, string>>({});
const userInput = ref("");
const rawVarsJson = ref("");
const outputSchemaJson = ref("");
const schemaError = ref("");

const running = ref(false);
const runError = ref("");
const runCells = ref<PlaygroundCell[]>([]);
const renderResult = ref<RenderResult | null>(null);
const renderError = ref("");
const rendering = ref(false);

// Modals
const newDraftModal = reactive({
  open: false,
  sourceVersion: "",
  busy: false,
  error: "",
});
const deleteDraftModal = reactive({ open: false, busy: false, error: "" });
const publishModal = reactive({
  open: false,
  commitMessage: "",
  deleteDraftAfterPublish: false,
  busy: false,
  error: "",
});
const varModal = reactive<{
  open: boolean;
  name: string;
  type: VariableSpec["type"];
  required: boolean;
  defaultText: string;
  enumText: string;
}>({
  open: false,
  name: "",
  type: "string",
  required: false,
  defaultText: "",
  enumText: "",
});
const insertSnippetModal = reactive({
  open: false,
  selectedId: "",
  alias: "",
  error: "",
});
const inspectSnippetModal = reactive({
  open: false,
  alias: "",
  uri: "",
  asset: null as Asset | null,
  boundVersion: null as number | null,
  content: "",
  loading: false,
});

const detectedTokens = computed(() => extractTemplateTokens(source.value));
const variables = computed(() =>
  readSchemaVariables(source.value.variablesSchema, detectedTokens.value.vars),
);
const placeholders = computed(() => extractPlaceholders(source.value));

const availableSnippets = computed(() =>
  props.snippets.filter((s) => !s.archivedAt && s.latestVersion > 0),
);

const snippetChips = computed(() => {
  const map = source.value.snippets ?? {};
  const keys = new Set([...detectedTokens.value.snippets, ...Object.keys(map)]);
  return [...keys].map((alias) => {
    const refObj = map[alias];
    const uri = refObj?.artifactURI ?? "";
    const parsedVer = snippetVersionFromURI(uri);
    const matched = props.snippets.find(
      (s) => uri && uri.startsWith(s.artifactURI + "/versions/"),
    );
    const displayVer =
      parsedVer ?? (matched && matched.latestVersion === 1 ? 1 : null);
    const hasUpgrade = Boolean(
      matched && parsedVer !== null && matched.latestVersion > parsedVer,
    );
    return {
      alias,
      uri,
      boundVer: parsedVer,
      displayVer,
      asset: matched ?? null,
      unbound: !uri,
      archived: Boolean(matched?.archivedAt),
      hasUpgrade,
    };
  });
});

function syncEditorsFromSource() {
  outputSchemaJson.value = source.value.outputSchema
    ? JSON.stringify(source.value.outputSchema, null, 2)
    : "";
  for (const v of variables.value) {
    if (!(v.name in varValues)) {
      varValues[v.name] =
        v.defaultValue !== undefined ? String(v.defaultValue) : "";
    }
  }
  for (const ph of placeholders.value) {
    if (!(ph.name in placeholderValues)) {
      placeholderValues[ph.name] = "";
    }
  }
}

function markDirty() {
  dirty.value = true;
}

function syncVarsObject(): JsonObject {
  if (rawVarsJson.value.trim()) {
    return parseJsonObject(rawVarsJson.value, "变量 JSON");
  }
  const out: JsonObject = {};
  for (const v of variables.value) {
    const raw = varValues[v.name];
    if (raw === undefined || raw === "") continue;
    out[v.name] = coerceValue(raw, v.type);
  }
  return out;
}

function syncPlaceholdersObject():
  | Record<string, RenderedMessage[]>
  | undefined {
  const list = placeholders.value;
  if (!list.length) return undefined;
  const out: Record<string, RenderedMessage[]> = {};
  let any = false;
  for (const ph of list) {
    const raw = (placeholderValues[ph.name] ?? "").trim();
    if (!raw) continue;
    let parsed: unknown;
    try {
      parsed = JSON.parse(raw);
    } catch {
      throw new Error(`占位符 ${ph.name} 不是合法的 JSON 消息数组`);
    }
    if (!Array.isArray(parsed)) {
      throw new Error(`占位符 ${ph.name} 必须是消息数组`);
    }
    out[ph.name] = parsed as RenderedMessage[];
    any = true;
  }
  return any ? out : undefined;
}

async function loadPrompt(id: string) {
  if (!id) return;
  const asset = props.prompts.find((p) => p.id === id);
  if (!asset) return;
  loadingAsset.value = true;
  conflict409.value = false;
  attemptedRun.value = false;
  runError.value = "";
  renderError.value = "";
  runCells.value = [];
  renderResult.value = null;
  try {
    const a = props.api.asset(id);
    const [dList, vList] = await Promise.all([
      allPages((cursor) => a.drafts(cursor)),
      allPages((cursor) => a.versions(cursor)),
    ]);
    drafts.value = dList;
    versions.value = vList;

    if (dList.length > 0) {
      const full = await a.draft(dList[0].draftID);
      currentDraft.value = full;
      source.value = clonePromptSource(
        full.promptSource ?? defaultPromptSource(asset.promptType ?? "text"),
      );
    } else if (vList.length > 0) {
      currentDraft.value = null;
      const latest = await a.version(vList[0].number);
      if (latest.kind === "prompt") {
        source.value = clonePromptSource({
          schemaVersion: latest.promptPayload.schemaVersion,
          templateSyntax: latest.promptPayload.templateSyntax,
          promptType: latest.promptPayload.promptType,
          body: latest.promptPayload.body,
          snippets: latest.promptPayload.snippets,
          variablesSchema: latest.promptPayload.variablesSchema,
          outputSchema: latest.promptPayload.outputSchema,
          recommendedModel: latest.promptPayload.recommendedModel,
        });
      }
    } else {
      currentDraft.value = null;
      source.value = defaultPromptSource(asset.promptType ?? "text");
    }
    dirty.value = false;
    compareTargetA.value = vList.length > 0 ? `v${vList[0].number}` : "inline";
    compareTargetB.value = "inline";
    syncEditorsFromSource();
  } catch (e) {
    runError.value = describe(e);
  } finally {
    loadingAsset.value = false;
  }
}

async function selectDraft(draftID: string) {
  if (!activePrompt.value || !draftID) return;
  loadingAsset.value = true;
  conflict409.value = false;
  draftMenuOpen.value = false;
  try {
    const full = await props.api.asset(activePrompt.value.id).draft(draftID);
    currentDraft.value = full;
    source.value = clonePromptSource(
      full.promptSource ??
        defaultPromptSource(activePrompt.value.promptType ?? "text"),
    );
    dirty.value = false;
    syncEditorsFromSource();
  } catch (e) {
    runError.value = describe(e);
  } finally {
    loadingAsset.value = false;
  }
}

async function saveDraft(): Promise<Draft | null> {
  if (!activePrompt.value) return null;
  saving.value = true;
  conflict409.value = false;
  runError.value = "";
  try {
    const a = props.api.asset(activePrompt.value.id);
    let saved: Draft;
    if (currentDraft.value) {
      saved = await a.save(
        currentDraft.value.draftID,
        currentDraft.value.revision,
        { promptSource: source.value },
      );
    } else {
      saved = await a.createDraft({ promptSource: source.value });
      drafts.value = await allPages((cursor) => a.drafts(cursor));
    }
    currentDraft.value = saved;
    dirty.value = false;
    drafts.value = drafts.value.map((d) =>
      d.draftID === saved.draftID
        ? { ...d, revision: saved.revision, updatedAt: saved.updatedAt }
        : d,
    );
    emit("toast", `已保存草稿（r${saved.revision}）`);
    return saved;
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) {
      conflict409.value = true;
    } else {
      runError.value = describe(e);
    }
    return null;
  } finally {
    saving.value = false;
  }
}

async function reloadAfterConflict() {
  if (!activePrompt.value || !currentDraft.value) return;
  if (
    typeof window !== "undefined" &&
    !window.confirm("重新加载将覆盖你当前未保存的本地编辑，确认继续？")
  ) {
    return;
  }
  await selectDraft(currentDraft.value.draftID);
  emit("toast", "已加载服务端最新草稿修订");
}

async function createNewDraft() {
  if (!activePrompt.value) return;
  newDraftModal.busy = true;
  newDraftModal.error = "";
  try {
    const a = props.api.asset(activePrompt.value.id);
    const verNum = newDraftModal.sourceVersion.trim();
    const created = verNum
      ? await a.createDraft({ sourceVersionNumber: Number(verNum) })
      : await a.createDraft({
          promptSource: defaultPromptSource(
            activePrompt.value.promptType ?? "text",
          ),
        });
    drafts.value = await allPages((cursor) => a.drafts(cursor));
    currentDraft.value = created;
    source.value = clonePromptSource(
      created.promptSource ??
        defaultPromptSource(activePrompt.value.promptType ?? "text"),
    );
    dirty.value = false;
    conflict409.value = false;
    syncEditorsFromSource();
    newDraftModal.open = false;
    emit("toast", verNum ? `已从 v${verNum} 复制新草稿` : "已新建空白草稿");
  } catch (e) {
    newDraftModal.error = describe(e);
  } finally {
    newDraftModal.busy = false;
  }
}

async function confirmDeleteDraft() {
  if (!activePrompt.value || !currentDraft.value) return;
  deleteDraftModal.busy = true;
  deleteDraftModal.error = "";
  try {
    const a = props.api.asset(activePrompt.value.id);
    await a.deleteDraft(
      currentDraft.value.draftID,
      currentDraft.value.revision,
    );
    deleteDraftModal.open = false;
    await loadPrompt(activePrompt.value.id);
    emit("toast", "已删除当前草稿");
  } catch (e) {
    deleteDraftModal.error = describe(e);
  } finally {
    deleteDraftModal.busy = false;
  }
}

function openPublishModal() {
  publishModal.commitMessage = "";
  publishModal.deleteDraftAfterPublish = false;
  publishModal.error = "";
  publishModal.open = true;
}

async function confirmPublish() {
  if (!activePrompt.value) return;
  const msg = publishModal.commitMessage.trim();
  if (!msg) {
    publishModal.error = "请填写提交说明";
    return;
  }
  publishModal.busy = true;
  publishModal.error = "";
  try {
    if (dirty.value || !currentDraft.value) {
      const saved = await saveDraft();
      if (!saved) {
        publishModal.error = conflict409.value
          ? "草稿修订冲突（409），请先解决冲突后再发布"
          : runError.value || "保存草稿失败";
        return;
      }
    }
    const res = await props.api.asset(activePrompt.value.id).publish({
      draftID: currentDraft.value!.draftID,
      expectedDraftRevision: currentDraft.value!.revision,
      commitMessage: msg,
      deleteDraftAfterPublish: publishModal.deleteDraftAfterPublish,
    });
    publishModal.open = false;
    await loadPrompt(activePrompt.value.id);
    emit("refreshWorkspace");
    emit(
      "toast",
      `已发布 v${res.version.number}${res.draftRetained ? "（草稿已保留）" : "（草稿已清理）"}`,
    );
  } catch (e) {
    publishModal.error = describe(e);
  } finally {
    publishModal.busy = false;
  }
}

async function runSingle() {
  if (!activePrompt.value) return;
  attemptedRun.value = true;
  if (rightView.value === "preview") {
    await runRenderPreview();
    return;
  }
  running.value = true;
  runError.value = "";
  try {
    const vars = syncVarsObject();
    const ph = syncPlaceholdersObject();
    const rec = source.value.recommendedModel;
    const model = modelA.value.trim();
    const res = await props.api.runPlayground({
      targets: [
        {
          label: currentDraft.value ? "当前编辑" : activePrompt.value.name,
          promptType: source.value.promptType,
          promptSource: source.value,
        },
      ],
      models: model
        ? [
            {
              model,
              temperature: rec?.temperature,
              maxTokens: rec?.maxTokens,
              topP: rec?.topP,
            },
          ]
        : undefined,
      variables: vars,
      placeholders: ph,
      userInput:
        source.value.promptType === "text" && userInput.value.trim()
          ? userInput.value
          : undefined,
    });
    runCells.value = res.cells ?? [];
  } catch (e) {
    runError.value = describe(e);
  } finally {
    running.value = false;
  }
}

async function runRenderPreview() {
  if (!activePrompt.value) return;
  attemptedRun.value = true;
  rendering.value = true;
  renderError.value = "";
  try {
    if (dirty.value || !currentDraft.value) {
      const saved = await saveDraft();
      if (!saved && !versions.value.length) {
        renderError.value = conflict409.value
          ? "修订冲突（409），请先刷新草稿"
          : runError.value || "无法保存草稿";
        return;
      }
    }
    const vars = syncVarsObject();
    const ph = syncPlaceholdersObject();
    const selector = currentDraft.value
      ? { draftID: currentDraft.value.draftID }
      : { versionNumber: versions.value[0].number };
    renderResult.value = await props.api.asset(activePrompt.value.id).render({
      ...selector,
      variables: vars,
      placeholders: ph,
    });
  } catch (e) {
    renderError.value = describe(e);
  } finally {
    rendering.value = false;
  }
}

function buildCompareTarget(key: string, label: string): PlaygroundTarget {
  if (key.startsWith("v") && activePrompt.value) {
    const num = Number(key.slice(1));
    return {
      label: `${label} (v${num})`,
      assetID: activePrompt.value.id,
      versionNumber: num,
    };
  }
  return {
    label: `${label} (当前编辑)`,
    promptType: source.value.promptType,
    promptSource: source.value,
  };
}

async function runCompare() {
  if (!activePrompt.value) return;
  running.value = true;
  runError.value = "";
  try {
    const vars = syncVarsObject();
    const ph = syncPlaceholdersObject();
    const mA = modelA.value.trim();
    const mB = modelB.value.trim();
    const models = [mA, mB]
      .filter((m, idx, arr) => Boolean(m) && arr.indexOf(m) === idx)
      .map((model) => ({
        model,
        temperature: source.value.recommendedModel?.temperature,
        maxTokens: source.value.recommendedModel?.maxTokens,
        topP: source.value.recommendedModel?.topP,
      }));
    const res = await props.api.runPlayground({
      targets: [
        buildCompareTarget(compareTargetA.value, "方案 A"),
        buildCompareTarget(compareTargetB.value, "方案 B"),
      ],
      models: models.length ? models : undefined,
      variables: vars,
      placeholders: ph,
      userInput:
        source.value.promptType === "text" && userInput.value.trim()
          ? userInput.value
          : undefined,
    });
    runCells.value = res.cells ?? [];
  } catch (e) {
    runError.value = describe(e);
  } finally {
    running.value = false;
  }
}

// Variable Chip Modal
function openVarModal(v: VariableSpec) {
  varModal.name = v.name;
  varModal.type = v.type;
  varModal.required = v.required;
  varModal.defaultText =
    v.defaultValue !== undefined ? String(v.defaultValue) : "";
  varModal.enumText = v.enumValues ? v.enumValues.join(", ") : "";
  varModal.open = true;
}

function saveVarModal() {
  const enumValues = varModal.enumText
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
  source.value.variablesSchema = upsertSchemaVariable(
    source.value.variablesSchema,
    {
      name: varModal.name,
      type: varModal.type,
      required: varModal.required,
      defaultValue: varModal.defaultText.trim() || undefined,
      enumValues: enumValues.length ? enumValues : undefined,
    },
  );
  if (varModal.defaultText.trim() && !varValues[varModal.name]) {
    varValues[varModal.name] = varModal.defaultText.trim();
  }
  markDirty();
  varModal.open = false;
  emit("toast", `已更新变量 {{${varModal.name}}} 规则`);
}

function deleteVarFromSchema() {
  source.value.variablesSchema = removeSchemaVariable(
    source.value.variablesSchema,
    varModal.name,
  );
  markDirty();
  varModal.open = false;
}

function applyOutputSchemaJson() {
  schemaError.value = "";
  try {
    const trimmed = outputSchemaJson.value.trim();
    source.value.outputSchema = trimmed
      ? parseJsonObject(trimmed, "outputSchema")
      : undefined;
    markDirty();
  } catch (e) {
    schemaError.value = describe(e);
  }
}

// Snippet Picker Modal
function openInsertSnippet() {
  const first = availableSnippets.value[0];
  insertSnippetModal.selectedId = first?.id ?? "";
  insertSnippetModal.alias = first ? slugifySnippetAlias(first.name) : "";
  insertSnippetModal.error = "";
  insertSnippetModal.open = true;
}

function onSelectSnippetOption(id: string) {
  insertSnippetModal.selectedId = id;
  const s = availableSnippets.value.find((item) => item.id === id);
  if (s) insertSnippetModal.alias = slugifySnippetAlias(s.name);
}

function confirmInsertSnippet() {
  const s = availableSnippets.value.find(
    (item) => item.id === insertSnippetModal.selectedId,
  );
  if (!s) {
    insertSnippetModal.error = "请先选择一个已发布版本的公共片段";
    return;
  }
  const alias = insertSnippetModal.alias.trim();
  if (!alias) {
    insertSnippetModal.error = "请填写引用别名";
    return;
  }
  const uri = buildSnippetVersionURI(s, s.latestVersion);
  source.value.snippets = {
    ...(source.value.snippets ?? {}),
    [alias]: { artifactURI: uri },
  };
  const tag = `{{> ${alias}}}`;
  if (source.value.promptType === "text") {
    const cur = source.value.body.template ?? "";
    if (!cur.includes(tag)) {
      source.value.body.template = cur ? `${tag}\n${cur}` : tag;
    }
  } else {
    const msgs = source.value.body.messages ?? [];
    const target = msgs.find((m) => m.role !== "placeholder") as
      | Extract<ChatMessage, { template: string }>
      | undefined;
    if (target) {
      if (!target.template.includes(tag)) {
        target.template = target.template ? `${tag}\n${target.template}` : tag;
      }
    } else {
      msgs.unshift({ role: "system", template: tag });
      source.value.body.messages = msgs;
    }
  }
  markDirty();
  insertSnippetModal.open = false;
  emit("toast", `已插入公共片段 {{> ${alias}}}（v${s.latestVersion}）`);
}

async function openInspectSnippet(chip: (typeof snippetChips.value)[number]) {
  inspectSnippetModal.alias = chip.alias;
  inspectSnippetModal.uri = chip.uri;
  inspectSnippetModal.asset = chip.asset;
  inspectSnippetModal.boundVersion = chip.displayVer;
  inspectSnippetModal.content = "";
  inspectSnippetModal.open = true;

  if (chip.asset && chip.displayVer) {
    inspectSnippetModal.loading = true;
    try {
      const clientForSnippet =
        !chip.asset.projectID && props.scope.project
          ? props.tenantApi
          : props.api;
      const ver: Version = await clientForSnippet
        .asset(chip.asset.id)
        .version(chip.displayVer);
      if (ver.kind === "snippet") {
        inspectSnippetModal.content = ver.snippetPayload.content;
      }
    } catch (e) {
      inspectSnippetModal.content = `加载片段正文失败：${describe(e)}`;
    } finally {
      inspectSnippetModal.loading = false;
    }
  }
}

function upgradeInspectedSnippet() {
  if (!inspectSnippetModal.asset) return;
  const s = inspectSnippetModal.asset;
  const uri = buildSnippetVersionURI(s, s.latestVersion);
  source.value.snippets = {
    ...(source.value.snippets ?? {}),
    [inspectSnippetModal.alias]: { artifactURI: uri },
  };
  markDirty();
  inspectSnippetModal.open = false;
  emit(
    "toast",
    `已将 {{> ${inspectSnippetModal.alias}}} 升级到 v${s.latestVersion}`,
  );
}

function removeInspectedSnippet() {
  if (!source.value.snippets) return;
  const next = { ...source.value.snippets };
  delete next[inspectSnippetModal.alias];
  source.value.snippets = Object.keys(next).length ? next : undefined;
  markDirty();
  inspectSnippetModal.open = false;
  emit("toast", `已移除引用绑定 ${inspectSnippetModal.alias}`);
}

// Chat message editing
function addChatMessage() {
  const list = source.value.body.messages ?? [];
  list.push({ role: "user", template: "" });
  source.value.body.messages = list;
  markDirty();
}

function addPlaceholder() {
  const list = source.value.body.messages ?? [];
  const name = list.some(
    (m) => m.role === "placeholder" && m.name === "history",
  )
    ? `history_${list.length}`
    : "history";
  list.push({ role: "placeholder", name, required: true });
  source.value.body.messages = list;
  placeholderValues[name] = "";
  markDirty();
}

function removeChatMessage(idx: number) {
  const list = source.value.body.messages ?? [];
  list.splice(idx, 1);
  source.value.body.messages = list;
  markDirty();
}

function updateRecommendedParam(
  key: "temperature" | "maxTokens" | "topP",
  raw: string,
) {
  const rec = { ...(source.value.recommendedModel ?? {}) };
  if (raw.trim() === "") {
    delete rec[key];
  } else {
    const n = Number(raw);
    if (!Number.isNaN(n)) rec[key] = n;
  }
  source.value.recommendedModel = Object.keys(rec).length ? rec : undefined;
  markDirty();
}

function onKeydown(e: KeyboardEvent) {
  if ((e.metaKey || e.ctrlKey) && e.key === "Enter") {
    e.preventDefault();
    if (compareMode.value) runCompare();
    else runSingle();
  }
}

watch(
  () => props.activePromptId,
  (id) => {
    if (id) loadPrompt(id);
  },
  { immediate: true },
);

onMounted(() => window.addEventListener("keydown", onKeydown));
onBeforeUnmount(() => window.removeEventListener("keydown", onKeydown));

const cellsForTarget = (targetIndex: number) =>
  runCells.value.filter((c) => c.targetIndex === targetIndex);
</script>

<template>
  <div v-if="!activePrompt" class="empty-state">
    <div class="card empty-card">
      <div class="logo" style="width: 36px; height: 36px; font-size: 16px">
        P
      </div>
      <div style="font-size: 16px; font-weight: 650">
        当前工作区还没有 Prompt
      </div>
      <div class="small muted">
        新建你的第一个 Text（Agent 指令）或 Chat（对话模板）Prompt，即可在
        Playground 中即时调试与发布。
      </div>
      <button
        type="button"
        class="btn btn-dark"
        style="margin-top: 6px"
        @click="emit('createPrompt')"
      >
        + 新建 Prompt
      </button>
    </div>
  </div>

  <template v-else>
    <!-- Prototype Clean 54px Topbar -->
    <div class="topbar">
      <div class="row" style="min-width: 0; gap: 10px">
        <select
          class="select"
          aria-label="选择 Prompt"
          style="font-weight: 600; max-width: 290px"
          :value="activePrompt.id"
          @change="
            emit('selectPrompt', ($event.target as HTMLSelectElement).value)
          "
        >
          <option v-for="p in prompts" :key="p.id" :value="p.id">
            {{ p.name }} ·
            {{ p.promptType === "chat" ? "Chat (直调)" : "Text (Agent)" }}
          </option>
        </select>

        <span v-if="activePrompt.latestVersion > 0" class="pill pill-gray">
          基于 v{{ activePrompt.latestVersion }}
        </span>

        <button
          v-if="dirty"
          type="button"
          class="btn btn-ghost btn-xs"
          style="color: var(--amber); font-weight: 550"
          :disabled="saving || Boolean(activePrompt.archivedAt)"
          @click="saveDraft"
        >
          {{ saving ? "保存中..." : "● 未保存 · 点击保存草稿" }}
        </button>
        <button
          v-else
          type="button"
          class="btn btn-ghost btn-xs muted"
          :disabled="saving || Boolean(activePrompt.archivedAt)"
          @click="saveDraft"
        >
          {{ currentDraft ? "已保存草稿" : "保存草稿" }}
        </button>

        <!-- Compact Drafts Dropdown Menu -->
        <div style="position: relative">
          <button
            type="button"
            class="btn btn-ghost btn-xs muted"
            @click="draftMenuOpen = !draftMenuOpen"
          >
            草稿{{ drafts.length ? ` (${drafts.length})` : "" }} ▾
          </button>
          <div
            v-if="draftMenuOpen"
            class="card"
            style="
              position: absolute;
              top: 30px;
              left: 0;
              z-index: 40;
              min-width: 210px;
              padding: 6px;
              box-shadow: var(--shadow);
            "
          >
            <div v-if="drafts.length" class="col" style="gap: 2px">
              <button
                v-for="(d, idx) in drafts"
                :key="d.draftID"
                type="button"
                class="nav-btn"
                :class="{ active: currentDraft?.draftID === d.draftID }"
                style="padding: 6px 8px; font-size: 12.5px"
                @click="selectDraft(d.draftID)"
              >
                <span>草稿 #{{ idx + 1 }}</span>
                <span class="xs muted mono">r{{ d.revision }}</span>
              </button>
            </div>
            <div v-else class="xs muted" style="padding: 6px 8px">
              尚无已保存草稿
            </div>
            <div
              style="
                border-top: 1px solid var(--border);
                margin-top: 6px;
                padding-top: 6px;
                display: flex;
                flex-direction: column;
                gap: 2px;
              "
            >
              <button
                type="button"
                class="nav-btn"
                style="padding: 6px 8px; font-size: 12.5px"
                :disabled="Boolean(activePrompt.archivedAt)"
                @click="
                  draftMenuOpen = false;
                  newDraftModal.sourceVersion = '';
                  newDraftModal.error = '';
                  newDraftModal.open = true;
                "
              >
                + 新建 / 从版本复制草稿
              </button>
              <button
                v-if="currentDraft"
                type="button"
                class="nav-btn"
                style="padding: 6px 8px; font-size: 12.5px; color: var(--red)"
                :disabled="Boolean(activePrompt.archivedAt)"
                @click="
                  draftMenuOpen = false;
                  deleteDraftModal.error = '';
                  deleteDraftModal.open = true;
                "
              >
                删除当前草稿
              </button>
            </div>
          </div>
        </div>
      </div>

      <div class="row">
        <button
          type="button"
          class="btn btn-sm"
          @click="
            compareMode = !compareMode;
            runCells = [];
          "
        >
          {{ compareMode ? "✕ 退出对比" : "+ 添加对比" }}
        </button>
        <button
          type="button"
          class="btn btn-sm"
          @click="emit('openDetail', activePrompt.id)"
        >
          版本与上线
        </button>
        <button
          type="button"
          class="btn btn-sm btn-dark"
          :disabled="Boolean(activePrompt.archivedAt)"
          @click="openPublishModal"
        >
          保存为新版本
        </button>
      </div>
    </div>

    <!-- Conflict 409 Banner -->
    <div
      v-if="conflict409"
      class="unknown-bar"
      role="alert"
      style="margin: 10px 20px 0"
    >
      <span class="small fw6">
        修订冲突（409）：远端草稿已被其他人更新，你的本地编辑已保留。
      </span>
      <button
        type="button"
        class="btn btn-sm btn-danger"
        @click="reloadAfterConflict"
      >
        刷新最新草稿
      </button>
    </div>

    <!-- Compare Mode (.compare-wrap) -->
    <div v-if="compareMode" class="compare-wrap">
      <div class="compare-vars">
        <span class="xs fw6 muted">共享测试变量</span>
        <template v-if="variables.length > 0">
          <div
            v-for="v in variables"
            :key="v.name"
            class="row"
            style="gap: 5px"
          >
            <label class="xs mono muted" :for="`cmp-var-${v.name}`">
              {{ v.name }}
            </label>
            <input
              :id="`cmp-var-${v.name}`"
              v-model="varValues[v.name]"
              class="input"
              style="height: 28px; width: 130px"
              :placeholder="
                v.defaultValue !== undefined ? String(v.defaultValue) : v.type
              "
            />
          </div>
        </template>
        <input
          v-model="rawVarsJson"
          class="input mono"
          aria-label="对比变量 JSON"
          style="height: 28px; width: 200px"
          placeholder='或填变量 JSON，如 {"name":"Ada"}'
        />
        <input
          v-if="source.promptType === 'text'"
          v-model="userInput"
          class="input"
          aria-label="对比用户输入"
          style="height: 28px; width: 180px"
          placeholder="可选 User Input"
        />
        <button
          type="button"
          class="btn btn-blue btn-sm"
          style="margin-left: auto"
          :disabled="running"
          @click="runCompare"
        >
          {{ running ? "运行对比中..." : "▶ 全部运行对比" }}
        </button>
      </div>

      <div
        v-if="runError"
        class="alert alert-red"
        role="alert"
        style="margin: 10px 20px 0"
      >
        {{ runError }}
      </div>

      <div class="compare-cols">
        <div class="compare-col">
          <div class="between">
            <div class="row">
              <span class="pill pill-gray">方案 A</span>
              <select
                v-model="compareTargetA"
                aria-label="方案 A 目标"
                class="select"
                style="height: 30px; padding: 3px 8px"
              >
                <option value="inline">当前编辑（未保存）</option>
                <option
                  v-for="v in versions"
                  :key="v.number"
                  :value="`v${v.number}`"
                >
                  v{{ v.number }}
                  {{ v.commitMessage ? `· ${v.commitMessage}` : "" }}
                </option>
              </select>
            </div>
            <input
              v-model="modelA"
              list="ps-models"
              aria-label="方案 A 模型"
              class="input mono"
              style="height: 30px; width: 170px"
              placeholder="默认模型"
            />
          </div>

          <div class="card output-card">
            <div
              class="between"
              style="padding: 10px 14px; border-bottom: 1px solid var(--border)"
            >
              <span class="small fw6">方案 A 输出</span>
              <span class="xs muted">
                {{ cellsForTarget(0).length }} 组结果
              </span>
            </div>
            <div class="output-box">
              <div
                v-if="!cellsForTarget(0).length"
                style="
                  height: 100%;
                  display: flex;
                  align-items: center;
                  justify-content: center;
                "
                class="muted small"
              >
                点击右上角「▶ 全部运行对比」并行评测两个版本或模型
              </div>
              <div
                v-for="(cell, idx) in cellsForTarget(0)"
                :key="idx"
                class="card"
                style="
                  padding: 12px 14px;
                  margin-bottom: 10px;
                  background: var(--bg);
                "
              >
                <div class="between xs muted" style="margin-bottom: 6px">
                  <span class="fw6" style="color: var(--text)">
                    {{ cell.targetLabel }} · {{ cell.model }}
                  </span>
                  <span>
                    {{ cell.latencyMs }}ms · {{ cell.totalTokens }} tok
                  </span>
                </div>
                <div v-if="cell.error" class="alert alert-red">
                  {{ cell.error }}
                </div>
                <div v-else>{{ cell.output }}</div>
              </div>
            </div>
          </div>
        </div>

        <div class="compare-col">
          <div class="between">
            <div class="row">
              <span class="pill pill-blue">方案 B</span>
              <select
                v-model="compareTargetB"
                aria-label="方案 B 目标"
                class="select"
                style="height: 30px; padding: 3px 8px"
              >
                <option value="inline">当前编辑（未保存）</option>
                <option
                  v-for="v in versions"
                  :key="v.number"
                  :value="`v${v.number}`"
                >
                  v{{ v.number }}
                  {{ v.commitMessage ? `· ${v.commitMessage}` : "" }}
                </option>
              </select>
            </div>
            <input
              v-model="modelB"
              list="ps-models"
              aria-label="方案 B 模型"
              class="input mono"
              style="height: 30px; width: 170px"
              placeholder="对比模型（可选）"
            />
          </div>

          <div class="card output-card">
            <div
              class="between"
              style="padding: 10px 14px; border-bottom: 1px solid var(--border)"
            >
              <span class="small fw6">方案 B 输出</span>
              <span class="xs muted">
                {{ cellsForTarget(1).length }} 组结果
              </span>
            </div>
            <div class="output-box">
              <div
                v-if="!cellsForTarget(1).length"
                style="
                  height: 100%;
                  display: flex;
                  align-items: center;
                  justify-content: center;
                "
                class="muted small"
              >
                选择对比版本或模型后运行对比
              </div>
              <div
                v-for="(cell, idx) in cellsForTarget(1)"
                :key="idx"
                class="card"
                style="
                  padding: 12px 14px;
                  margin-bottom: 10px;
                  background: var(--bg);
                "
              >
                <div class="between xs muted" style="margin-bottom: 6px">
                  <span class="fw6" style="color: var(--text)">
                    {{ cell.targetLabel }} · {{ cell.model }}
                  </span>
                  <span>
                    {{ cell.latencyMs }}ms · {{ cell.totalTokens }} tok
                  </span>
                </div>
                <div v-if="cell.error" class="alert alert-red">
                  {{ cell.error }}
                </div>
                <div v-else>{{ cell.output }}</div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- Single-Mode Split Playground (.pg-body — Prototype Exact) -->
    <div v-else class="pg-body">
      <!-- Left Editor Pane -->
      <section class="pg-left">
        <div
          class="between"
          style="padding: 10px 20px; border-bottom: 1px solid var(--border)"
        >
          <div class="row">
            <input
              v-model="modelA"
              list="ps-models"
              aria-label="运行模型"
              class="input"
              style="height: 30px; width: 172px; font-size: 12.5px"
              placeholder="默认模型 (group/fast)"
            />
            <button
              type="button"
              class="btn btn-ghost btn-xs"
              @click="showParams = !showParams"
            >
              ⚙ 参数
            </button>
          </div>
          <div class="row">
            <template v-if="source.promptType === 'chat'">
              <button type="button" class="btn btn-xs" @click="addChatMessage">
                + 消息
              </button>
              <button type="button" class="btn btn-xs" @click="addPlaceholder">
                + 历史占位
              </button>
            </template>
            <button
              type="button"
              class="btn btn-xs"
              style="
                color: var(--violet);
                border-color: var(--violet-border);
                background: var(--violet-soft);
              "
              @click="openInsertSnippet"
            >
              + 插入公共片段
            </button>
          </div>
        </div>

        <div class="pg-pane-scroll">
          <!-- Collapsible Recommended Parameters -->
          <div
            v-if="showParams"
            class="card"
            style="padding: 12px 14px; background: var(--bg)"
          >
            <div class="grid-3">
              <div class="col">
                <label class="xs muted" for="param-temp">temperature</label>
                <input
                  id="param-temp"
                  type="number"
                  step="0.1"
                  class="input mono"
                  :value="source.recommendedModel?.temperature ?? ''"
                  placeholder="0.2"
                  @input="
                    updateRecommendedParam(
                      'temperature',
                      ($event.target as HTMLInputElement).value,
                    )
                  "
                />
              </div>
              <div class="col">
                <label class="xs muted" for="param-max">maxTokens</label>
                <input
                  id="param-max"
                  type="number"
                  class="input mono"
                  :value="source.recommendedModel?.maxTokens ?? ''"
                  placeholder="2048"
                  @input="
                    updateRecommendedParam(
                      'maxTokens',
                      ($event.target as HTMLInputElement).value,
                    )
                  "
                />
              </div>
              <div class="col">
                <label class="xs muted" for="param-topp">topP</label>
                <input
                  id="param-topp"
                  type="number"
                  step="0.05"
                  class="input mono"
                  :value="source.recommendedModel?.topP ?? ''"
                  placeholder="1"
                  @input="
                    updateRecommendedParam(
                      'topP',
                      ($event.target as HTMLInputElement).value,
                    )
                  "
                />
              </div>
            </div>
            <div
              v-if="source.promptType === 'text'"
              class="xs muted"
              style="margin-top: 8px"
            >
              注：Text (Agent) 场景下参数仅作推荐值，线上运行以 Agent 配置为准。
            </div>
          </div>

          <div v-if="loadingAsset" class="small muted">正在加载...</div>

          <!-- Text Editor -->
          <template v-else-if="source.promptType === 'text'">
            <div class="between">
              <span class="xs fw6 muted">系统提示词（Text）</span>
              <span class="xs muted">
                输入 <code v-pre>{{ 变量名 }}</code> 自动生成右侧输入框 ·
                <code v-pre>\{{</code> 输出字面花括号
              </span>
            </div>
            <textarea
              v-model="source.body.template"
              aria-label="文本模板"
              class="pg-editor"
              placeholder="在此编写系统指令，例如：&#10;{{> security_rules}}&#10;你是 {{company}} 的智能助手，请用 {{tone}} 的语气回答用户问题。"
              @input="markDirty"
            />
          </template>

          <!-- Chat Editor -->
          <template v-else>
            <div class="between">
              <span class="xs muted">对话消息模板 (Chat)</span>
              <span class="xs muted">
                支持 System / User / Assistant 与历史消息占位符
              </span>
            </div>

            <div
              v-for="(msg, idx) in source.body.messages ?? []"
              :key="idx"
              class="chat-card"
              :class="{ ph: msg.role === 'placeholder' }"
            >
              <div class="chat-card-bar">
                <template v-if="msg.role === 'placeholder'">
                  <div class="row">
                    <span class="pill pill-blue">历史占位符</span>
                    <input
                      v-model="msg.name"
                      aria-label="占位符名称"
                      class="input mono"
                      style="height: 24px; padding: 2px 8px; width: 140px"
                      @input="markDirty"
                    />
                    <label class="row xs muted" style="cursor: pointer">
                      <input
                        v-model="msg.required"
                        type="checkbox"
                        @change="markDirty"
                      />
                      必填
                    </label>
                  </div>
                </template>
                <template v-else>
                  <select
                    v-model="msg.role"
                    aria-label="消息角色"
                    class="select"
                    style="height: 24px; padding: 1px 8px; font-weight: 600"
                    @change="markDirty"
                  >
                    <option value="system">System</option>
                    <option value="user">User</option>
                    <option value="assistant">Assistant</option>
                  </select>
                </template>
                <button
                  type="button"
                  class="btn btn-ghost btn-xs"
                  aria-label="移除消息"
                  @click="removeChatMessage(idx)"
                >
                  ✕
                </button>
              </div>
              <textarea
                v-if="msg.role !== 'placeholder'"
                v-model="msg.template"
                aria-label="消息模板"
                class="textarea mono"
                style="
                  width: 100%;
                  border: none;
                  border-radius: 0;
                  min-height: 88px;
                  resize: vertical;
                "
                placeholder="输入该角色的消息模板..."
                @input="markDirty"
              />
              <div v-else class="xs muted" style="padding: 8px 12px">
                运行时将在此位置插入
                <code>{{ msg.name }}</code> 的多轮历史消息数组。
              </div>
            </div>

            <div class="card" style="padding: 10px 14px">
              <div class="between">
                <span class="small fw6">结构化输出（Output Schema）</span>
                <button
                  type="button"
                  class="btn btn-ghost btn-xs"
                  @click="showOutputSchema = !showOutputSchema"
                >
                  {{ showOutputSchema ? "收起" : "展开配置" }}
                </button>
              </div>
              <textarea
                v-if="showOutputSchema"
                v-model="outputSchemaJson"
                aria-label="outputSchema"
                class="textarea mono"
                style="width: 100%; min-height: 96px; margin-top: 8px"
                placeholder='{"type":"object","properties":{"summary":{"type":"string"}}}'
                @change="applyOutputSchemaJson"
              />
              <div v-if="schemaError" class="xs" style="color: var(--red)">
                {{ schemaError }}
              </div>
            </div>
          </template>

          <!-- Auto-detected Variable Chips (Prototype Clean) -->
          <div class="col" style="gap: 7px">
            <span class="xs fw6 muted">
              已识别变量（点击调整必填、枚举或默认值）
            </span>
            <div class="chip-bar">
              <button
                v-for="v in variables"
                :key="v.name"
                type="button"
                class="var-chip"
                @click="openVarModal(v)"
              >
                <span v-text="`{{${v.name}}}`" />
                <span v-if="v.required" style="color: var(--red)">*</span>
              </button>
              <span v-if="!variables.length" class="xs muted">
                在正文中输入 <code v-pre>{{ 变量名 }}</code> 将自动识别
              </span>
            </div>
          </div>

          <!-- Referenced Snippet Chips (Prototype Clean) -->
          <div v-if="snippetChips.length > 0" class="col" style="gap: 7px">
            <span class="xs fw6 muted">
              引用的公共片段（自动锁定不可变版本，点击查看或升级）
            </span>
            <div class="chip-bar">
              <button
                v-for="chip in snippetChips"
                :key="chip.alias"
                type="button"
                class="snip-chip"
                :class="{ warn: chip.unbound || chip.archived }"
                @click="openInspectSnippet(chip)"
              >
                <span>
                  ❖ {{ chip.asset?.name ?? chip.alias }}
                  <template v-if="chip.displayVer !== null">
                    · v{{ chip.displayVer }}
                  </template>
                </span>
                <span
                  v-if="chip.unbound"
                  class="xs fw6"
                  style="color: var(--red)"
                >
                  未绑定
                </span>
                <span
                  v-else-if="chip.archived"
                  class="xs fw6"
                  style="color: var(--red)"
                >
                  已归档
                </span>
                <span
                  v-else-if="chip.hasUpgrade"
                  class="xs fw6"
                  style="color: var(--accent)"
                >
                  有 v{{ chip.asset?.latestVersion }}
                </span>
              </button>
            </div>
          </div>
        </div>
      </section>

      <!-- Right Variables & Output Pane (Prototype Exact) -->
      <section class="pg-right">
        <div class="pg-pane-scroll">
          <!-- Variables Input Card (Vertical Full-Width Stack) -->
          <div class="card" style="padding: 15px 16px">
            <div class="between" style="margin-bottom: 12px">
              <span class="small fw6">测试变量</span>
              <span class="xs muted">{{ variables.length }} 个变量</span>
            </div>

            <div class="col" style="gap: 11px">
              <div
                v-for="v in variables"
                :key="v.name"
                class="col"
                style="gap: 5px"
              >
                <div class="between">
                  <label class="xs mono fw6" :for="`var-in-${v.name}`">
                    {{ v.name }}
                    <span v-if="v.required" style="color: var(--red)">*</span>
                  </label>
                  <span v-if="v.defaultValue !== undefined" class="xs muted">
                    默认: {{ v.defaultValue }}
                  </span>
                </div>
                <select
                  v-if="v.enumValues && v.enumValues.length > 0"
                  :id="`var-in-${v.name}`"
                  v-model="varValues[v.name]"
                  :aria-label="`变量 ${v.name}`"
                  class="select"
                  :class="{
                    'input-err':
                      attemptedRun &&
                      v.required &&
                      !(varValues[v.name] ?? '').trim(),
                  }"
                  style="width: 100%"
                >
                  <option value="">请选择...</option>
                  <option v-for="opt in v.enumValues" :key="opt" :value="opt">
                    {{ opt }}
                  </option>
                </select>
                <input
                  v-else
                  :id="`var-in-${v.name}`"
                  v-model="varValues[v.name]"
                  :aria-label="`变量 ${v.name}`"
                  class="input"
                  :class="{
                    'input-err':
                      attemptedRun &&
                      v.required &&
                      !(varValues[v.name] ?? '').trim(),
                  }"
                  style="width: 100%"
                  :placeholder="`输入 ${v.name}`"
                />
              </div>

              <div v-if="!variables.length" class="xs muted">
                当前模板未声明输入变量，可直接运行或预览。
              </div>

              <!-- Chat placeholders -->
              <div
                v-for="ph in placeholders"
                :key="ph.name"
                class="col"
                style="gap: 5px"
              >
                <label class="xs mono fw6" :for="`ph-in-${ph.name}`">
                  {{ ph.name }}（历史消息数组）
                  <span v-if="ph.required" style="color: var(--red)">*</span>
                </label>
                <textarea
                  :id="`ph-in-${ph.name}`"
                  v-model="placeholderValues[ph.name]"
                  :aria-label="`${ph.name} 消息数组`"
                  class="textarea mono"
                  style="width: 100%; min-height: 58px"
                  placeholder='[{"role":"assistant","content":"Earlier response"}]'
                />
              </div>

              <!-- Text prompt optional user input (compact single line) -->
              <div
                v-if="source.promptType === 'text'"
                class="col"
                style="gap: 5px"
              >
                <label class="xs muted" for="pg-user-input">
                  测试用户输入（可选）
                </label>
                <input
                  id="pg-user-input"
                  v-model="userInput"
                  class="input"
                  style="width: 100%"
                  placeholder="输入一句用户提问以测试模型回复..."
                />
              </div>
            </div>
          </div>

          <!-- Output / Rendered Preview Card -->
          <div class="card output-card">
            <div
              class="between"
              style="padding: 10px 14px; border-bottom: 1px solid var(--border)"
            >
              <div class="seg" role="tablist">
                <button
                  type="button"
                  class="seg-btn"
                  :class="{ active: rightView === 'output' }"
                  @click="rightView = 'output'"
                >
                  模型回复
                </button>
                <button
                  type="button"
                  class="seg-btn"
                  :class="{ active: rightView === 'preview' }"
                  @click="rightView = 'preview'"
                >
                  完整提示词预览
                </button>
              </div>
              <button
                type="button"
                class="btn btn-blue btn-sm"
                :disabled="running || rendering"
                @click="runSingle"
              >
                {{
                  running || rendering
                    ? "运行中..."
                    : rightView === "preview"
                      ? "▶ 渲染预览"
                      : "▶ 运行 (⌘↵)"
                }}
              </button>
            </div>

            <!-- Output Tab -->
            <template v-if="rightView === 'output'">
              <div
                v-if="runError"
                class="alert alert-red"
                role="alert"
                style="margin: 12px"
              >
                {{ runError }}
              </div>
              <div v-if="runCells.length > 0" class="output-box">
                <div class="between xs muted" style="margin-bottom: 10px">
                  <span>
                    模型：<strong style="color: var(--text)">
                      {{ runCells[0].model }}
                    </strong>
                  </span>
                  <span>
                    {{ runCells[0].latencyMs }}ms ·
                    {{ runCells[0].promptTokens }}→{{
                      runCells[0].completionTokens
                    }}
                    ({{ runCells[0].totalTokens }} tokens)
                  </span>
                </div>
                <div
                  v-if="runCells[0].error"
                  class="alert alert-red"
                  role="alert"
                >
                  {{ runCells[0].error }}
                </div>
                <div v-else>{{ runCells[0].output }}</div>
              </div>
              <div
                v-else
                class="output-box"
                style="
                  padding: 48px 16px;
                  text-align: center;
                  display: flex;
                  flex-direction: column;
                  align-items: center;
                  gap: 6px;
                "
              >
                <div
                  style="
                    font-size: 13.5px;
                    font-weight: 500;
                    color: var(--text-2);
                  "
                >
                  点击右上角「▶ 运行」测试当前 Prompt
                </div>
                <div class="xs muted" style="max-width: 340px">
                  切换到「完整提示词预览」可零费用查看展开公共片段与变量替换后的真实文本
                </div>
              </div>
            </template>

            <!-- Rendered Prompt Preview Tab -->
            <template v-else>
              <div
                v-if="renderError"
                class="alert alert-red"
                role="alert"
                style="margin: 12px"
              >
                {{ renderError }}
              </div>
              <div
                v-if="renderResult"
                class="output-box"
                :class="{ 'dark-code': renderResult.promptType === 'text' }"
              >
                <template v-if="renderResult.promptType === 'text'">
                  <div>{{ renderResult.systemPrompt }}</div>
                  <div
                    style="
                      margin-top: 14px;
                      padding-top: 10px;
                      border-top: 1px solid #27272a;
                      color: #a1a1aa;
                      font-size: 11.5px;
                    "
                  >
                    <div>
                      variablesDigest: {{ renderResult.variablesDigest }}
                    </div>
                    <div>
                      snippetURIs:
                      {{
                        renderResult.manifest.snippetURIs.length
                          ? renderResult.manifest.snippetURIs.join(", ")
                          : "无"
                      }}
                    </div>
                  </div>
                </template>
                <template v-else>
                  <div
                    v-for="(m, idx) in renderResult.messages ?? []"
                    :key="idx"
                    class="chat-bubble"
                  >
                    <div class="xs fw6 muted" style="margin-bottom: 4px">
                      {{ m.role.toUpperCase() }}
                    </div>
                    <pre
                      style="
                        margin: 0;
                        white-space: pre-wrap;
                        font-family: var(--mono);
                        font-size: 12.5px;
                      "
                      >{{ m.content }}</pre
                    >
                  </div>
                  <div class="xs muted mono" style="margin-top: 10px">
                    <div>
                      variablesDigest: {{ renderResult.variablesDigest }}
                    </div>
                    <div>
                      snippetURIs:
                      {{
                        renderResult.manifest.snippetURIs.length
                          ? renderResult.manifest.snippetURIs.join(", ")
                          : "无"
                      }}
                    </div>
                  </div>
                </template>
              </div>
              <div
                v-else
                class="output-box"
                style="
                  display: flex;
                  flex-direction: column;
                  align-items: center;
                  justify-content: center;
                  text-align: center;
                  gap: 8px;
                "
              >
                <div class="fw6" style="font-size: 14px">
                  点击右上角「▶ 渲染预览」查看完整展开文本
                </div>
                <div class="xs muted" style="max-width: 340px">
                  服务端将展开所有公共片段与变量，并返回 PromptManifest 摘要
                </div>
              </div>
            </template>
          </div>
        </div>
      </section>
    </div>

    <datalist id="ps-models">
      <option value="group/fast" />
      <option value="test-model" />
      <option value="gpt-5.4" />
      <option value="claude-sonnet-4-6" />
    </datalist>

    <!-- Variable Settings Modal -->
    <Modal
      :open="varModal.open"
      :title="`变量设置：{{${varModal.name}}}`"
      @close="varModal.open = false"
    >
      <div class="grid-2">
        <div class="col">
          <label class="small fw6" for="vm-type">字段类型</label>
          <select id="vm-type" v-model="varModal.type" class="select">
            <option value="string">string</option>
            <option value="integer">integer</option>
            <option value="number">number</option>
            <option value="boolean">boolean</option>
            <option value="array">array</option>
            <option value="object">object</option>
          </select>
        </div>
        <div class="col">
          <label class="small fw6" for="vm-default">默认值（可选）</label>
          <input
            id="vm-default"
            v-model="varModal.defaultText"
            class="input"
            placeholder="留空表示无默认值"
          />
        </div>
      </div>

      <div class="col">
        <label class="small fw6" for="vm-enum"
          >允许枚举值（可选，逗号分隔）</label
        >
        <input
          id="vm-enum"
          v-model="varModal.enumText"
          class="input"
          placeholder="例如 concise, detailed, friendly"
        />
      </div>

      <label class="row small" style="cursor: pointer">
        <input v-model="varModal.required" type="checkbox" />
        <span>设为必填变量（未传时渲染或发布校验将报错）</span>
      </label>

      <template #footer>
        <button
          type="button"
          class="btn btn-ghost btn-sm"
          @click="deleteVarFromSchema"
        >
          从 Schema 移除
        </button>
        <div class="row">
          <button type="button" class="btn" @click="varModal.open = false">
            取消
          </button>
          <button type="button" class="btn btn-dark" @click="saveVarModal">
            保存规则
          </button>
        </div>
      </template>
    </Modal>

    <!-- Insert Snippet Picker Modal -->
    <Modal
      :open="insertSnippetModal.open"
      title="插入公共片段"
      @close="insertSnippetModal.open = false"
    >
      <div v-if="insertSnippetModal.error" class="alert alert-red" role="alert">
        {{ insertSnippetModal.error }}
      </div>

      <div v-if="!availableSnippets.length" class="alert alert-blue">
        当前工作区和租户下还没有已发布版本的公共片段，请先到左侧「公共片段」创建并发布至少一个版本。
      </div>

      <template v-else>
        <div class="col">
          <label class="small fw6" for="ins-snip-sel">选择公共片段</label>
          <select
            id="ins-snip-sel"
            class="select"
            :value="insertSnippetModal.selectedId"
            @change="
              onSelectSnippetOption(($event.target as HTMLSelectElement).value)
            "
          >
            <option v-for="s in availableSnippets" :key="s.id" :value="s.id">
              {{ s.name }} · v{{ s.latestVersion }} ·
              {{ s.projectID ? "项目共享" : "公司共享" }}
            </option>
          </select>
        </div>

        <div class="col">
          <label class="small fw6" for="ins-snip-alias">引用别名</label>
          <input
            id="ins-snip-alias"
            v-model="insertSnippetModal.alias"
            class="input mono"
            placeholder="例如 security_rules"
          />
          <div class="xs muted">
            将在模板中插入
            <code
              >&#123;&#123;&gt;
              {{ insertSnippetModal.alias || "alias" }}&#125;&#125;</code
            >
            并自动绑定该片段最新已发布版本的 <code>artifactURI</code>。
          </div>
        </div>
      </template>

      <template #footer>
        <span />
        <div class="row">
          <button
            type="button"
            class="btn"
            @click="insertSnippetModal.open = false"
          >
            取消
          </button>
          <button
            type="button"
            class="btn btn-dark"
            :disabled="!availableSnippets.length"
            @click="confirmInsertSnippet"
          >
            确认插入
          </button>
        </div>
      </template>
    </Modal>

    <!-- Inspect / Upgrade Snippet Modal -->
    <Modal
      :open="inspectSnippetModal.open"
      :title="`公共片段：${inspectSnippetModal.asset?.name ?? inspectSnippetModal.alias}`"
      @close="inspectSnippetModal.open = false"
    >
      <div class="between">
        <div class="row">
          <span class="pill pill-violet mono">
            &#123;&#123;&gt; {{ inspectSnippetModal.alias }}&#125;&#125;
          </span>
          <span
            v-if="inspectSnippetModal.boundVersion !== null"
            class="pill pill-gray"
          >
            当前绑定 v{{ inspectSnippetModal.boundVersion }}
          </span>
          <span
            v-if="
              inspectSnippetModal.asset &&
              inspectSnippetModal.boundVersion !== null &&
              inspectSnippetModal.asset.latestVersion >
                inspectSnippetModal.boundVersion
            "
            class="pill pill-green"
          >
            最新 v{{ inspectSnippetModal.asset.latestVersion }}
          </span>
        </div>
        <span class="xs muted">
          {{ inspectSnippetModal.asset?.projectID ? "项目共享" : "公司共享" }}
        </span>
      </div>

      <div class="xs mono muted" style="word-break: break-all">
        {{ inspectSnippetModal.uri || "未绑定 artifactURI" }}
      </div>

      <div v-if="inspectSnippetModal.loading" class="small muted">
        正在读取片段内容...
      </div>
      <pre v-else-if="inspectSnippetModal.content" class="code-block">{{
        inspectSnippetModal.content
      }}</pre>

      <template #footer>
        <button
          type="button"
          class="btn btn-danger-soft btn-sm"
          @click="removeInspectedSnippet"
        >
          移除引用
        </button>
        <div class="row">
          <button
            type="button"
            class="btn"
            @click="inspectSnippetModal.open = false"
          >
            关闭
          </button>
          <button
            v-if="
              inspectSnippetModal.asset &&
              inspectSnippetModal.boundVersion !== null &&
              inspectSnippetModal.asset.latestVersion >
                inspectSnippetModal.boundVersion
            "
            type="button"
            class="btn btn-dark"
            @click="upgradeInspectedSnippet"
          >
            升级到 v{{ inspectSnippetModal.asset.latestVersion }}
          </button>
        </div>
      </template>
    </Modal>

    <!-- New Draft Modal -->
    <Modal
      :open="newDraftModal.open"
      title="新建草稿"
      @close="newDraftModal.open = false"
    >
      <div v-if="newDraftModal.error" class="alert alert-red" role="alert">
        {{ newDraftModal.error }}
      </div>
      <div class="col">
        <label class="small fw6" for="nd-ver">从已发布版本复制（可选）</label>
        <select
          id="nd-ver"
          v-model="newDraftModal.sourceVersion"
          class="select"
        >
          <option value="">空白草稿</option>
          <option
            v-for="v in versions"
            :key="v.number"
            :value="String(v.number)"
          >
            v{{ v.number }} {{ v.commitMessage ? `· ${v.commitMessage}` : "" }}
          </option>
        </select>
      </div>
      <template #footer>
        <span />
        <div class="row">
          <button type="button" class="btn" @click="newDraftModal.open = false">
            取消
          </button>
          <button
            type="button"
            class="btn btn-dark"
            :disabled="newDraftModal.busy"
            @click="createNewDraft"
          >
            确认
          </button>
        </div>
      </template>
    </Modal>

    <!-- Delete Draft Modal -->
    <Modal
      :open="deleteDraftModal.open"
      title="删除当前草稿"
      @close="deleteDraftModal.open = false"
    >
      <div v-if="deleteDraftModal.error" class="alert alert-red" role="alert">
        {{ deleteDraftModal.error }}
      </div>
      <div class="small">
        确定删除当前草稿（修订 r{{
          currentDraft?.revision
        }}）吗？删除后无法恢复。
      </div>
      <template #footer>
        <span />
        <div class="row">
          <button
            type="button"
            class="btn"
            @click="deleteDraftModal.open = false"
          >
            取消
          </button>
          <button
            type="button"
            class="btn btn-danger"
            :disabled="deleteDraftModal.busy"
            @click="confirmDeleteDraft"
          >
            确认
          </button>
        </div>
      </template>
    </Modal>

    <!-- Publish New Version Modal -->
    <Modal
      :open="publishModal.open"
      title="保存为不可变新版本"
      @close="publishModal.open = false"
    >
      <div v-if="publishModal.error" class="alert alert-red" role="alert">
        {{ publishModal.error }}
      </div>
      <div class="col">
        <label class="small fw6" for="pub-msg">提交说明</label>
        <input
          id="pub-msg"
          v-model="publishModal.commitMessage"
          class="input"
          placeholder="例如：补充退款边界规则并收紧语气"
        />
      </div>
      <label class="row small" style="cursor: pointer">
        <input v-model="publishModal.deleteDraftAfterPublish" type="checkbox" />
        <span>发布后删除草稿</span>
      </label>
      <template #footer>
        <span class="xs muted">
          发布前若草稿有未保存改动，系统将自动保存。
        </span>
        <div class="row">
          <button type="button" class="btn" @click="publishModal.open = false">
            取消
          </button>
          <button
            type="button"
            class="btn btn-dark"
            :disabled="publishModal.busy"
            @click="confirmPublish"
          >
            {{ publishModal.busy ? "发布中..." : "确认" }}
          </button>
        </div>
      </template>
    </Modal>
  </template>
</template>
