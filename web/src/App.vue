<script setup lang="ts">
import { computed, onMounted, reactive, ref } from "vue";
import { allPages, client, describe, type Scope } from "./api/client";
import AssetModal from "./components/AssetModal.vue";
import ScopeModal from "./components/ScopeModal.vue";
import type { Alias, Asset, Kind, Metadata, NewAsset } from "./types/prompt";
import { defaultPromptSource, defaultSnippetSource } from "./utils/prompt";
import EvalsView from "./views/EvalsView.vue";
import PlaygroundWorkbench from "./views/PlaygroundWorkbench.vue";
import PromptDetailView from "./views/PromptDetailView.vue";
import PromptsListView from "./views/PromptsListView.vue";
import SnippetDetailView from "./views/SnippetDetailView.vue";
import SnippetsListView from "./views/SnippetsListView.vue";

type PageId =
  | "playground"
  | "prompts"
  | "prompt-detail"
  | "snippets"
  | "snippet-detail"
  | "evals";

const STORAGE_KEY = "prompt-studio.scope";

function loadSavedScope(): Scope {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    if (!raw) return { token: "", tenant: "", project: "" };
    const parsed = JSON.parse(raw);
    return {
      token: typeof parsed?.token === "string" ? parsed.token : "",
      tenant: typeof parsed?.tenant === "string" ? parsed.tenant : "",
      project: typeof parsed?.project === "string" ? parsed.project : "",
    };
  } catch {
    return { token: "", tenant: "", project: "" };
  }
}

const scope = reactive<Scope>(loadSavedScope());
const connectForm = reactive({
  token: scope.token,
  tenant: scope.tenant,
  mode: (scope.project ? "project" : "tenant") as "project" | "tenant",
  project: scope.project,
});
const connectError = ref("");
const connected = ref(Boolean(scope.token && scope.tenant));
const scopeModalOpen = ref(false);

const page = ref<PageId>("playground");
const activePromptId = ref("");
const archivedActivePrompt = ref<Asset | null>(null);
const activeSnippetId = ref("");
const activeSnippetIsTenant = ref(false);
const evalInitialPromptId = ref("");
const evalInitialVersion = ref<number | undefined>(undefined);

const prompts = ref<Asset[]>([]);
const projectSnippets = ref<Asset[]>([]);
const tenantSnippets = ref<Asset[]>([]);
const includeArchivedPrompts = ref(false);
const includeArchivedSnippets = ref(false);
const promptAliases = ref<Record<string, Alias[]>>({});
const snippetActiveCounts = ref<Record<string, number>>({});
const loadingList = ref(false);
const listError = ref("");

const createModal = reactive<{ open: boolean; kind: Kind }>({
  open: false,
  kind: "prompt",
});

const toasts = ref<{ id: number; text: string }[]>([]);
let toastSeq = 0;
function toast(text: string) {
  const id = ++toastSeq;
  toasts.value.push({ id, text });
  setTimeout(() => {
    toasts.value = toasts.value.filter((t) => t.id !== id);
  }, 3200);
}

const api = computed(() => client({ ...scope }));
const tenantApi = computed(() =>
  client({ token: scope.token, tenant: scope.tenant, project: "" }),
);

const scopeLabel = computed(() =>
  scope.project
    ? `${scope.tenant} / ${scope.project}`
    : `${scope.tenant} / 租户共享`,
);

const allSnippets = computed<Asset[]>(() => {
  if (!scope.project) return tenantSnippets.value;
  const seen = new Set<string>();
  const merged: Asset[] = [];
  for (const s of [...projectSnippets.value, ...tenantSnippets.value]) {
    if (!seen.has(s.id)) {
      seen.add(s.id);
      merged.push(s);
    }
  }
  return merged;
});

const activePrompts = computed(() =>
  prompts.value.filter((p) => !p.archivedAt),
);

const activePrompt = computed(
  () =>
    prompts.value.find((p) => p.id === activePromptId.value) ??
    (archivedActivePrompt.value?.id === activePromptId.value
      ? archivedActivePrompt.value
      : null) ??
    activePrompts.value[0] ??
    prompts.value[0] ??
    null,
);

const activeSnippet = computed(
  () => allSnippets.value.find((s) => s.id === activeSnippetId.value) ?? null,
);

const activeSnippetApi = computed(() => {
  if (!activeSnippet.value) return api.value;
  const isTenantShared = !activeSnippet.value.projectID;
  return isTenantShared && scope.project ? tenantApi.value : api.value;
});

function persistScope(next: Scope) {
  scope.token = next.token;
  scope.tenant = next.tenant;
  scope.project = next.project;
  localStorage.setItem(STORAGE_KEY, JSON.stringify({ ...scope }));
}

async function refreshWorkspace() {
  if (!connected.value) return;
  loadingList.value = true;
  listError.value = "";
  try {
    const [promptItems, projSnips, tenSnips] = await Promise.all([
      allPages((cursor) =>
        api.value.list({
          kind: "prompt",
          includeArchived: includeArchivedPrompts.value,
          cursor,
        }),
      ),
      scope.project
        ? allPages((cursor) =>
            api.value.list({
              kind: "snippet",
              includeArchived: includeArchivedSnippets.value,
              cursor,
            }),
          )
        : Promise.resolve([] as Asset[]),
      allPages((cursor) =>
        tenantApi.value.list({
          kind: "snippet",
          includeArchived: includeArchivedSnippets.value,
          cursor,
        }),
      ).catch(() => [] as Asset[]),
    ]);

    prompts.value = promptItems;
    projectSnippets.value = projSnips;
    tenantSnippets.value = tenSnips;

    if (
      !activePromptId.value ||
      (!promptItems.some((p) => p.id === activePromptId.value) &&
        !(
          page.value === "prompt-detail" &&
          archivedActivePrompt.value?.id === activePromptId.value
        ))
    ) {
      activePromptId.value =
        promptItems.find((p) => !p.archivedAt)?.id ?? promptItems[0]?.id ?? "";
    }
    if (
      activeSnippetId.value &&
      !allSnippets.value.some((s) => s.id === activeSnippetId.value)
    ) {
      activeSnippetId.value = "";
      if (page.value === "snippet-detail") page.value = "snippets";
    }

    const [aliasEntries, depEntries] = await Promise.all([
      Promise.all(
        promptItems.map(async (p) => {
          try {
            const res = await api.value.asset(p.id).aliases();
            return [p.id, res.items ?? []] as const;
          } catch {
            return [p.id, [] as Alias[]] as const;
          }
        }),
      ),
      Promise.all(
        allSnippets.value.map(async (s) => {
          try {
            const c =
              !s.projectID && scope.project ? tenantApi.value : api.value;
            const d = await c.asset(s.id).dependents();
            return [s.id, (d.activeItems ?? []).length] as const;
          } catch {
            return [s.id, 0] as const;
          }
        }),
      ),
    ]);
    promptAliases.value = Object.fromEntries(aliasEntries);
    snippetActiveCounts.value = Object.fromEntries(depEntries);
  } catch (e) {
    listError.value = describe(e);
  } finally {
    loadingList.value = false;
  }
}

async function refreshAliasesFor(assetId: string) {
  try {
    const res = await api.value.asset(assetId).aliases();
    promptAliases.value = {
      ...promptAliases.value,
      [assetId]: res.items ?? [],
    };
  } catch {
    // ignore transient alias refresh error
  }
}

async function applyScope(next: Scope) {
  persistScope(next);
  connected.value = true;
  scopeModalOpen.value = false;
  activePromptId.value = "";
  activeSnippetId.value = "";
  if (page.value === "prompt-detail") page.value = "prompts";
  if (page.value === "snippet-detail") page.value = "snippets";
  await refreshWorkspace();
  toast(`已切换工作区：${scopeLabel.value}`);
}

async function submitConnectForm() {
  const token = connectForm.token.trim();
  const tenant = connectForm.tenant.trim();
  const project =
    connectForm.mode === "project" ? connectForm.project.trim() : "";
  if (!token) {
    connectError.value = "请填写 Bearer Token";
    return;
  }
  if (!tenant) {
    connectError.value = "请填写 Tenant ID";
    return;
  }
  if (connectForm.mode === "project" && !project) {
    connectError.value = "项目作用域必须填写 Project ID";
    return;
  }
  connectError.value = "";
  persistScope({ token, tenant, project });
  connected.value = true;
  await refreshWorkspace();
  if (listError.value) {
    connectError.value = listError.value;
    connected.value = false;
    return;
  }
  toast(`已连接 ${scopeLabel.value}`);
}

function disconnect() {
  localStorage.removeItem(STORAGE_KEY);
  scope.token = "";
  scope.tenant = "";
  scope.project = "";
  connectForm.token = "";
  connectForm.tenant = "";
  connectForm.project = "";
  connectForm.mode = "project";
  connected.value = false;
  scopeModalOpen.value = false;
  prompts.value = [];
  projectSnippets.value = [];
  tenantSnippets.value = [];
  promptAliases.value = {};
  activePromptId.value = "";
  activeSnippetId.value = "";
}

function openCreate(kind: Kind) {
  createModal.kind = kind;
  createModal.open = true;
}

async function handleCreateAsset(payload: NewAsset | Partial<Metadata>) {
  const created = await api.value.create(payload as NewAsset);
  if (created.kind === "prompt" && created.promptType) {
    await api.value
      .asset(created.id)
      .createDraft({ promptSource: defaultPromptSource(created.promptType) });
    await refreshWorkspace();
    activePromptId.value = created.id;
    page.value = "playground";
    toast(`已创建 Prompt「${created.name}」并初始化草稿`);
  } else {
    await api.value
      .asset(created.id)
      .createDraft({ snippetSource: defaultSnippetSource() });
    await refreshWorkspace();
    activeSnippetId.value = created.id;
    activeSnippetIsTenant.value = !created.projectID;
    page.value = "snippet-detail";
    toast(`已创建公共片段「${created.name}」`);
  }
}

function openPromptInPlayground(id: string) {
  activePromptId.value = id;
  page.value = "playground";
}

function openPromptDetail(id: string) {
  activePromptId.value = id;
  page.value = "prompt-detail";
}

function openSnippetDetail(asset: Asset) {
  activeSnippetId.value = asset.id;
  activeSnippetIsTenant.value = !asset.projectID;
  page.value = "snippet-detail";
}

function openEvalsFor(promptId?: string, versionNumber?: number) {
  evalInitialPromptId.value = promptId ?? activePromptId.value;
  evalInitialVersion.value = versionNumber;
  page.value = "evals";
}

function prodVersionOf(id: string): number | null {
  const found = (promptAliases.value[id] ?? []).find(
    (a) => a.alias === "production",
  );
  return found?.versionNumber ?? null;
}

async function toggleIncludeArchivedPrompts(val: boolean) {
  includeArchivedPrompts.value = val;
  await refreshWorkspace();
}

async function toggleIncludeArchivedSnippets(val: boolean) {
  includeArchivedSnippets.value = val;
  await refreshWorkspace();
}

onMounted(() => {
  if (connected.value) refreshWorkspace();
});
</script>

<template>
  <div class="shell">
    <!-- Left 4-Item Sidebar (Prototype Exact) -->
    <aside class="sidebar">
      <div class="ws-header">
        <div class="logo">P</div>
        <div class="ws-meta">
          <div class="ws-name">Prompt Studio</div>
          <button
            type="button"
            class="ws-project"
            :title="connected ? scopeLabel : '点击配置连接'"
            @click="connected ? (scopeModalOpen = true) : null"
          >
            <span class="ws-project-label">
              {{ connected ? scopeLabel : "未连接工作区" }}
            </span>
            <span v-if="connected" style="flex-shrink: 0">▾</span>
          </button>
        </div>
      </div>

      <nav class="nav" aria-label="主导航">
        <button
          type="button"
          class="nav-btn"
          :class="{ active: page === 'playground' }"
          :disabled="!connected"
          @click="page = 'playground'"
        >
          <span class="nav-left">
            <span class="nav-ico">▶</span>
            <span>Playground</span>
          </span>
        </button>

        <button
          type="button"
          class="nav-btn"
          :class="{ active: page === 'prompts' || page === 'prompt-detail' }"
          :disabled="!connected"
          @click="page = 'prompts'"
        >
          <span class="nav-left">
            <span class="nav-ico">◈</span>
            <span>Prompts</span>
          </span>
          <span class="pill pill-gray">{{ prompts.length }}</span>
        </button>

        <button
          type="button"
          class="nav-btn"
          :class="{ active: page === 'snippets' || page === 'snippet-detail' }"
          :disabled="!connected"
          @click="page = 'snippets'"
        >
          <span class="nav-left">
            <span class="nav-ico">❖</span>
            <span>公共片段</span>
          </span>
          <span class="pill pill-gray">{{ allSnippets.length }}</span>
        </button>

        <button
          type="button"
          class="nav-btn"
          :class="{ active: page === 'evals' }"
          :disabled="!connected"
          @click="openEvalsFor()"
        >
          <span class="nav-left">
            <span class="nav-ico">✦</span>
            <span>评测与回放</span>
          </span>
        </button>
      </nav>

      <template v-if="connected && prompts.length > 0">
        <div class="sidebar-sec">最近打开</div>
        <div class="nav recent-list">
          <button
            v-for="p in prompts.slice(0, 12)"
            :key="p.id"
            type="button"
            class="nav-btn"
            :class="{
              active:
                activePromptId === p.id &&
                (page === 'playground' || page === 'prompt-detail'),
            }"
            style="padding: 6px 10px; font-size: 12.5px"
            @click="openPromptDetail(p.id)"
          >
            <span class="nav-left">
              <span
                class="dot"
                :style="{
                  background: prodVersionOf(p.id)
                    ? 'var(--green)'
                    : 'var(--border-strong)',
                }"
              />
              <span>{{ p.name }}</span>
            </span>
            <span class="xs muted">
              {{ p.latestVersion ? `v${p.latestVersion}` : "草稿" }}
            </span>
          </button>
        </div>
      </template>

      <div class="sidebar-foot">
        <button
          v-if="connected"
          type="button"
          class="role-box"
          @click="scopeModalOpen = true"
        >
          <span>{{ scope.project ? "项目作用域" : "租户共享" }}</span>
          <span class="fw6" style="color: var(--text)">切换 ▾</span>
        </button>
        <div v-else class="xs muted" style="padding: 0 4px">
          请在右侧连接工作区后开始使用
        </div>
      </div>
    </aside>

    <!-- Main Canvas -->
    <main class="main">
      <!-- Unconnected Clean Onboarding Card -->
      <div v-if="!connected" class="connect-screen">
        <form class="card connect-card" @submit.prevent="submitConnectForm">
          <div class="row" style="gap: 12px">
            <div
              class="logo"
              style="width: 34px; height: 34px; font-size: 15px"
            >
              P
            </div>
            <div>
              <div style="font-size: 16px; font-weight: 650">
                连接到 Prompt Studio
              </div>
              <div class="xs muted">
                使用 Forge 凭据与租户/项目上下文进入工作台
              </div>
            </div>
          </div>

          <div v-if="connectError" class="alert alert-red" role="alert">
            {{ connectError }}
          </div>

          <div class="col">
            <label class="small fw6" for="init-token">Bearer Token</label>
            <input
              id="init-token"
              v-model="connectForm.token"
              type="password"
              class="input mono"
              placeholder="输入 Bearer Token"
              autocomplete="off"
            />
          </div>

          <div class="col">
            <label class="small fw6" for="init-tenant">Tenant ID</label>
            <input
              id="init-tenant"
              v-model="connectForm.tenant"
              class="input mono"
              placeholder="例如 t_767d0159113adcf8bffedcb9"
            />
          </div>

          <div class="col">
            <label class="small fw6" for="init-mode">作用域</label>
            <select id="init-mode" v-model="connectForm.mode" class="select">
              <option value="project">项目</option>
              <option value="tenant">租户共享</option>
            </select>
          </div>

          <div v-if="connectForm.mode === 'project'" class="col">
            <label class="small fw6" for="init-project">Project ID</label>
            <input
              id="init-project"
              v-model="connectForm.project"
              class="input mono"
              placeholder="例如 p_6a54419083fafae1df96c90f"
            />
          </div>

          <button type="submit" class="btn btn-dark" style="height: 36px">
            连接
          </button>
        </form>
      </div>

      <!-- Connected Views -->
      <template v-else>
        <div
          v-if="listError"
          class="alert alert-red"
          role="alert"
          style="margin: 12px 20px 0"
        >
          <div class="between">
            <span>加载工作区失败：{{ listError }}</span>
            <button type="button" class="btn btn-xs" @click="refreshWorkspace">
              重试
            </button>
          </div>
        </div>

        <PlaygroundWorkbench
          v-if="page === 'playground'"
          :api="api"
          :tenant-api="tenantApi"
          :scope="scope"
          :prompts="prompts"
          :snippets="allSnippets"
          :active-prompt-id="activePrompt?.id ?? ''"
          :prompt-aliases="promptAliases"
          @select-prompt="(id) => (activePromptId = id)"
          @open-detail="openPromptDetail"
          @create-prompt="openCreate('prompt')"
          @refresh-workspace="refreshWorkspace"
          @toast="toast"
        />

        <PromptsListView
          v-else-if="page === 'prompts'"
          :prompts="prompts"
          :aliases-map="promptAliases"
          :include-archived="includeArchivedPrompts"
          :loading="loadingList"
          @create="openCreate('prompt')"
          @open-playground="openPromptInPlayground"
          @open-detail="openPromptDetail"
          @toggle-archived="toggleIncludeArchivedPrompts"
          @refresh="refreshWorkspace"
        />

        <PromptDetailView
          v-else-if="page === 'prompt-detail' && activePrompt"
          :api="api"
          :scope="scope"
          :asset="activePrompt"
          :snippets="allSnippets"
          @back="page = 'prompts'"
          @open-playground="openPromptInPlayground(activePrompt.id)"
          @open-evals="(ver) => openEvalsFor(activePrompt.id, ver)"
          @archived="(a) => (archivedActivePrompt = a)"
          @updated="
            async () => {
              await refreshWorkspace();
              await refreshAliasesFor(activePrompt.id);
            }
          "
          @toast="toast"
        />

        <SnippetsListView
          v-else-if="page === 'snippets'"
          :snippets="allSnippets"
          :active-counts="snippetActiveCounts"
          :has-project-scope="Boolean(scope.project)"
          :include-archived="includeArchivedSnippets"
          :loading="loadingList"
          @create="openCreate('snippet')"
          @open-detail="openSnippetDetail"
          @toggle-archived="toggleIncludeArchivedSnippets"
          @refresh="refreshWorkspace"
        />

        <SnippetDetailView
          v-else-if="page === 'snippet-detail' && activeSnippet"
          :api="activeSnippetApi"
          :asset="activeSnippet"
          :is-tenant-shared="!activeSnippet.projectID"
          @back="page = 'snippets'"
          @updated="refreshWorkspace"
          @toast="toast"
        />

        <EvalsView
          v-else-if="page === 'evals'"
          :api="api"
          :prompts="prompts"
          :initial-prompt-id="evalInitialPromptId || activePrompt?.id || ''"
          :initial-version="evalInitialVersion"
          @open-detail="openPromptDetail"
          @toast="toast"
        />

        <div v-else class="empty-state">
          <div class="card empty-card">
            <div class="fw6">未找到选中资产</div>
            <button
              type="button"
              class="btn btn-dark"
              @click="page = 'prompts'"
            >
              返回 Prompts 列表
            </button>
          </div>
        </div>
      </template>
    </main>

    <!-- Modals -->
    <ScopeModal
      :open="scopeModalOpen"
      :scope="scope"
      @close="scopeModalOpen = false"
      @apply="applyScope"
      @disconnect="disconnect"
    />

    <AssetModal
      :open="createModal.open"
      :kind="createModal.kind"
      :scope-label="scopeLabel"
      :submit="handleCreateAsset"
      @close="createModal.open = false"
    />

    <!-- Global Toast Stack -->
    <div class="toast-wrap" aria-live="polite">
      <div v-for="t in toasts" :key="t.id" class="toast" role="status">
        {{ t.text }}
      </div>
    </div>
  </div>
</template>
