<script setup lang="ts">
import { ref, computed, watch } from "vue";
import { client, describe, type Scope } from "../api/client";
import type { Asset, Kind, PromptType } from "../types/prompt";
import AssetModal from "../components/AssetModal.vue";
import Playground from "./Playground.vue";
import Evaluations from "./Evaluations.vue";
import Studio from "./Studio.vue";
import Versions from "./Versions.vue";
import Metrics from "./Metrics.vue";
import Releases from "./Releases.vue";
import Dependencies from "./Dependencies.vue";
const { scope } = defineProps<{ scope: Scope }>();
const dirty = defineModel<boolean>("dirty", { required: true });
const api = client(scope);
const kind = ref<Kind>("prompt"),
  type = ref<PromptType | "">(""),
  query = ref(""),
  archived = ref(false);
const rows = ref<Asset[]>([]),
  active = ref<Asset>(),
  cursor = ref(""),
  loading = ref(false),
  error = ref("");
const tab = ref("草稿"),
  dialog = ref<"create" | "edit" | "archive">();
const tabs = computed(() => [
  "草稿",
  "版本与对比",
  ...(kind.value === "prompt"
    ? ["Playground", "评测", "发布与审计", "运行指标"]
    : ["引用关系"]),
]);
const apiAsset = computed(() =>
  active.value ? api.asset(active.value.id) : undefined,
);
let seq = 0;
async function load(more = false) {
  const id = ++seq;
  loading.value = true;
  error.value = "";
  if (!more) {
    rows.value = [];
    cursor.value = "";
  }
  try {
    const page = await api.list({
      kind: kind.value,
      query: query.value,
      promptType: (kind.value === "prompt" && type.value) || undefined,
      includeArchived: archived.value,
      cursor: more ? cursor.value : undefined,
    });
    if (seq !== id) return;
    rows.value.push(...(page.items || []));
    cursor.value = page.nextCursor || "";
    if (!active.value && rows.value.length) select(rows.value[0]);
  } catch (e) {
    if (seq === id) error.value = describe(e);
  } finally {
    if (seq === id) loading.value = false;
  }
}
watch(
  [kind, type, archived, query],
  (_, before, cleanup) => {
    ++seq;
    const timer = setTimeout(
      () => load(),
      before?.[3] !== query.value ? 220 : 0,
    );
    cleanup(() => clearTimeout(timer));
  },
  { immediate: true },
);
function leave(discard = true) {
  if (dirty.value && !confirm("丢弃未保存的草稿修改？")) return false;
  if (discard) dirty.value = false;
  return true;
}
function changeKind(k: Kind) {
  if (k === kind.value || !leave()) return;
  active.value = undefined;
  kind.value = k;
  type.value = "";
  query.value = "";
  tab.value = "草稿";
}
function select(asset: Asset) {
  if (active.value?.id === asset.id || !leave()) return;
  active.value = asset;
  tab.value = asset.archivedAt ? "版本与对比" : "草稿";
}
function open(t: string) {
  if (t !== tab.value && leave()) tab.value = t;
}
function done(asset: Asset) {
  if (dialog.value !== "edit") dirty.value = false;
  dialog.value = undefined;
  active.value = asset;
  if (asset.archivedAt) tab.value = "版本与对比";
  else if (!asset.latestVersion) tab.value = "草稿";
  query.value = "";
  type.value = "";
  load();
}
async function refresh() {
  const current = apiAsset.value;
  if (!current) return;
  try {
    const asset = await current.get();
    if (current === apiAsset.value) {
      active.value = asset;
      load();
    }
  } catch (e) {
    if (current === apiAsset.value) error.value = describe(e);
  }
}
</script>
<template>
  <div class="shell">
    <aside class="directory stack">
      <div class="row">
        <b>资产目录</b
        ><button
          class="end primary"
          @click="leave(false) && (dialog = 'create')"
        >
          ＋ 新建
        </button>
      </div>
      <div class="muted scope">
        {{ scope.tenant }} / {{ scope.project || "租户共享" }}
      </div>
      <div class="segment">
        <button :aria-pressed="kind === 'prompt'" @click="changeKind('prompt')">
          Prompts</button
        ><button
          :aria-pressed="kind === 'snippet'"
          @click="changeKind('snippet')"
        >
          Snippets
        </button>
      </div>
      <input
        type="search"
        placeholder="搜索名称或描述"
        aria-label="搜索资产"
        maxlength="128"
        v-model.trim="query"
      />
      <div class="row">
        <select v-if="kind === 'prompt'" aria-label="类型筛选" v-model="type">
          <option value="">全部类型</option>
          <option>text</option>
          <option>chat</option>
        </select>
        <label class="check"
          ><input type="checkbox" v-model="archived" />包含已归档</label
        >
      </div>
      <div class="alert" v-if="error" role="alert">{{ error }}</div>
      <div class="assets">
        <button
          v-for="a in rows"
          :key="a.id"
          @click="select(a)"
          :aria-pressed="a.id === active?.id"
        >
          <b>{{ a.name }}</b
          ><small
            >{{ a.promptType || "snippet" }} ·
            {{
              a.archivedAt
                ? "已归档"
                : a.latestVersion
                  ? "v" + a.latestVersion
                  : "未发布"
            }}</small
          >
        </button>
        <p class="muted pad" v-if="!rows.length && !loading && !error">
          没有匹配的资产
        </p>
        <button v-if="cursor" :disabled="loading" @click="load(true)">
          加载更多
        </button>
        <p class="muted" v-if="loading">加载中…</p>
      </div>
    </aside>
    <main class="workspace" v-if="active && apiAsset" :key="active.id">
      <div class="heading stack">
        <div class="row">
          <h1>{{ active.name }}</h1>
          <span class="pill">{{ active.promptType || "snippet" }}</span
          ><span class="pill amber" v-if="active.archivedAt">已归档</span
          ><span class="muted" v-else>{{
            active.latestVersion ? "v" + active.latestVersion : "未发布"
          }}</span>
          <template v-if="!active.archivedAt"
            ><button class="end" @click="dialog = 'edit'">编辑资产</button
            ><button @click="leave(false) && (dialog = 'archive')">
              归档
            </button></template
          >
        </div>
        <div
          class="row muted"
          v-if="active.description || Object.keys(active.labels || {}).length"
        >
          {{ active.description
          }}<span class="pill" v-for="(v, k) in active.labels" :key="k"
            >{{ k }} = {{ v }}</span
          >
        </div>
        <nav>
          <button
            v-for="t in tabs"
            :key="t"
            :aria-current="tab === t"
            @click="open(t)"
          >
            {{ t }}
          </button>
        </nav>
      </div>
      <div class="content">
        <Studio
          v-if="tab === '草稿'"
          :api="apiAsset"
          :scope="scope"
          :asset="active"
          v-model:dirty="dirty"
          @published="refresh"
        />
        <Versions v-else-if="tab === '版本与对比'" :api="apiAsset" />
        <Playground
          v-else-if="tab === 'Playground'"
          :api="apiAsset"
          :asset="active"
        />
        <Evaluations v-else-if="tab === '评测'" :api="apiAsset" />
        <Metrics v-else-if="tab === '运行指标'" :api="apiAsset" />
        <Releases
          v-else-if="kind === 'prompt'"
          :api="apiAsset"
          :asset="active"
        />
        <Dependencies v-else :api="apiAsset" />
      </div>
    </main>
    <main v-else class="empty">
      <h2>{{ kind === "prompt" ? "Prompt 工作区" : "共享片段库" }}</h2>
      <p>
        从目录选择资产，或新建{{
          kind === "prompt" ? "文本或聊天 Prompt" : "可复用片段"
        }}。
      </p>
    </main>
    <AssetModal
      v-if="dialog"
      :api="api"
      :kind="kind"
      :asset="dialog === 'create' ? undefined : active"
      :archive="dialog === 'archive'"
      @close="dialog = undefined"
      @done="done"
    />
  </div>
</template>
