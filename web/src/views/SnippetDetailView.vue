<script setup lang="ts">
import { computed, reactive, ref, watch } from "vue";
import { allPages, describe, type Client } from "../api/client";
import AssetModal from "../components/AssetModal.vue";
import Modal from "../components/Modal.vue";
import type {
  Asset,
  Dependents,
  Draft,
  DraftSummary,
  Metadata,
  NewAsset,
  SnippetSource,
  Version,
  VersionSummary,
} from "../types/prompt";
import {
  defaultSnippetSource,
  envLabel,
  envPillClass,
  formatShortTime,
  renderDiffHtml,
  snippetVersionFromURI,
  versionTextForDiff,
} from "../utils/prompt";

const props = defineProps<{
  api: Client;
  asset: Asset;
  isTenantShared: boolean;
}>();

const emit = defineEmits<{
  back: [];
  updated: [];
  toast: [message: string];
}>();

const drafts = ref<DraftSummary[]>([]);
const currentDraft = ref<Draft | null>(null);
const draftSource = ref<SnippetSource>(defaultSnippetSource());
const versions = ref<VersionSummary[]>([]);
const versionCache = ref<Record<number, Version>>({});
const dependents = ref<Dependents | null>(null);

const selectedMode = ref<"draft" | "version">("draft");
const selectedVerNum = ref<number | null>(null);
const activeTab = ref<"content" | "dependents">("content");
const showDiff = ref(false);
const diffMode = ref<"side-by-side" | "line-by-line">("side-by-side");

const saving = ref(false);
const error = ref("");
const dirty = ref(false);

const editModalOpen = ref(false);
const archiveModal = reactive({ open: false, busy: false, error: "" });
const publishModal = reactive({
  open: false,
  commitMessage: "",
  deleteDraftAfterPublish: false,
  busy: false,
  error: "",
});

const assetApi = computed(() => props.api.asset(props.asset.id));
const selectedVersion = computed<Version | null>(() =>
  selectedVerNum.value !== null
    ? (versionCache.value[selectedVerNum.value] ?? null)
    : null,
);

const latestVersionNum = computed(() => versions.value[0]?.number ?? 0);
const hasIllegalMustache = computed(() =>
  draftSource.value.content.includes("{{"),
);

const activeCountByVer = computed(() => {
  const counts: Record<number, number> = {};
  for (const item of dependents.value?.activeItems ?? []) {
    const v =
      snippetVersionFromURI(item.snippetVersionURI) ??
      (latestVersionNum.value === 1 ? 1 : null);
    if (v !== null) counts[v] = (counts[v] ?? 0) + 1;
  }
  return counts;
});

const diffHtmlContent = computed(() => {
  if (!showDiff.value || !selectedVersion.value) return "";
  const latestV = versionCache.value[latestVersionNum.value];
  if (!latestV || latestV.number === selectedVersion.value.number) return "";
  return renderDiffHtml(
    `历史版本 · v${selectedVersion.value.number}`,
    versionTextForDiff(selectedVersion.value),
    `最新版本 · v${latestV.number}`,
    versionTextForDiff(latestV),
    diffMode.value,
  );
});

async function ensureVersionLoaded(num: number): Promise<Version> {
  if (versionCache.value[num]) return versionCache.value[num];
  const full = await assetApi.value.version(num);
  versionCache.value = { ...versionCache.value, [num]: full };
  return full;
}

async function loadAll() {
  error.value = "";
  try {
    const [dList, vList, deps] = await Promise.all([
      allPages((cursor) => assetApi.value.drafts(cursor)),
      allPages((cursor) => assetApi.value.versions(cursor)),
      assetApi.value.dependents().catch(() => null),
    ]);
    drafts.value = dList;
    versions.value = vList;
    dependents.value = deps;

    if (dList.length > 0) {
      const full = await assetApi.value.draft(dList[0].draftID);
      currentDraft.value = full;
      draftSource.value = full.snippetSource
        ? { ...full.snippetSource }
        : defaultSnippetSource();
      dirty.value = false;
    } else {
      currentDraft.value = null;
      draftSource.value = defaultSnippetSource();
      dirty.value = false;
    }

    if (vList.length > 0) {
      selectedVerNum.value = vList[0].number;
      await ensureVersionLoaded(vList[0].number);
      if (vList.length > 1) await ensureVersionLoaded(vList[1].number);
    } else {
      selectedVerNum.value = null;
    }

    selectedMode.value = currentDraft.value
      ? "draft"
      : vList.length > 0
        ? "version"
        : "draft";
  } catch (e) {
    error.value = describe(e);
  }
}

async function selectVersion(num: number) {
  selectedMode.value = "version";
  showDiff.value = false;
  selectedVerNum.value = num;
  await ensureVersionLoaded(num);
  if (latestVersionNum.value && latestVersionNum.value !== num) {
    await ensureVersionLoaded(latestVersionNum.value);
  }
}

async function openCompareWithLatest(num: number) {
  await selectVersion(num);
  showDiff.value = true;
}

async function createDraftFrom(sourceVersionNumber?: number) {
  error.value = "";
  try {
    const created = sourceVersionNumber
      ? await assetApi.value.createDraft({ sourceVersionNumber })
      : await assetApi.value.createDraft({
          snippetSource: defaultSnippetSource(),
        });
    currentDraft.value = created;
    draftSource.value = created.snippetSource
      ? { ...created.snippetSource }
      : defaultSnippetSource();
    dirty.value = false;
    drafts.value = await allPages((cursor) => assetApi.value.drafts(cursor));
    selectedMode.value = "draft";
    showDiff.value = false;
    emit(
      "toast",
      sourceVersionNumber
        ? `已将 v${sourceVersionNumber} 的内容克隆到草稿`
        : "已新建片段草稿",
    );
  } catch (e) {
    error.value = describe(e);
  }
}

async function saveDraft(): Promise<Draft | null> {
  saving.value = true;
  error.value = "";
  try {
    const saved = currentDraft.value
      ? await assetApi.value.save(
          currentDraft.value.draftID,
          currentDraft.value.revision,
          { snippetSource: draftSource.value },
        )
      : await assetApi.value.createDraft({ snippetSource: draftSource.value });
    currentDraft.value = saved;
    dirty.value = false;
    drafts.value = await allPages((cursor) => assetApi.value.drafts(cursor));
    emit("toast", `已保存草稿（r${saved.revision}）`);
    return saved;
  } catch (e) {
    error.value = describe(e);
    return null;
  } finally {
    saving.value = false;
  }
}

async function deleteCurrentDraft() {
  if (!currentDraft.value) return;
  error.value = "";
  try {
    await assetApi.value.deleteDraft(
      currentDraft.value.draftID,
      currentDraft.value.revision,
    );
    await loadAll();
    emit("toast", "已删除草稿");
  } catch (e) {
    error.value = describe(e);
  }
}

function openPublish() {
  publishModal.commitMessage = "";
  publishModal.deleteDraftAfterPublish = false;
  publishModal.error = "";
  publishModal.open = true;
}

async function confirmPublish() {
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
        publishModal.error = error.value || "保存草稿失败";
        return;
      }
    }
    const res = await assetApi.value.publish({
      draftID: currentDraft.value!.draftID,
      expectedDraftRevision: currentDraft.value!.revision,
      commitMessage: msg,
      deleteDraftAfterPublish: publishModal.deleteDraftAfterPublish,
    });
    publishModal.open = false;
    await loadAll();
    emit("updated");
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

async function handleEditMetadata(payload: NewAsset | Partial<Metadata>) {
  await assetApi.value.update(payload as Partial<Metadata>);
  emit("updated");
  emit("toast", "已更新片段属性");
}

async function confirmArchive() {
  archiveModal.busy = true;
  archiveModal.error = "";
  try {
    await assetApi.value.archive();
    archiveModal.open = false;
    emit("updated");
    emit("toast", `已永久归档 ${props.asset.name}`);
  } catch (e) {
    archiveModal.error = describe(e);
  } finally {
    archiveModal.busy = false;
  }
}

function copyText(text: string) {
  navigator.clipboard?.writeText(text).catch(() => {});
  emit("toast", "已复制片段正文");
}

watch(
  () => props.asset.id,
  () => {
    versionCache.value = {};
    loadAll();
  },
  { immediate: true },
);
</script>

<template>
  <!-- Prototype Exact Topbar -->
  <div class="topbar">
    <div class="row">
      <button type="button" class="btn btn-xs btn-ghost" @click="emit('back')">
        ← 公共片段
      </button>
      <h1 style="margin: 0; font-size: 15.5px; font-weight: 650">
        {{ asset.name }}
      </h1>
      <span class="pill" :class="isTenantShared ? 'pill-violet' : 'pill-gray'">
        {{ isTenantShared ? "公司共享" : "项目共享" }}
      </span>
      <span v-if="asset.archivedAt" class="pill pill-gray">
        已归档（不可逆）
      </span>
    </div>

    <div class="row">
      <button
        v-if="
          selectedMode === 'version' &&
          selectedVersion &&
          latestVersionNum > 0 &&
          selectedVersion.number !== latestVersionNum
        "
        type="button"
        class="btn btn-sm"
        :class="{ 'btn-dark': showDiff }"
        @click="showDiff = !showDiff"
      >
        {{ showDiff ? "退出对比" : "与最新版对比" }}
      </button>
      <button
        v-if="
          !asset.archivedAt && selectedMode === 'version' && selectedVersion
        "
        type="button"
        class="btn btn-sm btn-dark"
        @click="createDraftFrom(selectedVersion.number)"
      >
        基于 v{{ selectedVersion.number }} 编辑新草稿
      </button>
      <button
        v-if="!asset.archivedAt && selectedMode === 'draft' && currentDraft"
        type="button"
        class="btn btn-sm btn-dark"
        :disabled="hasIllegalMustache"
        @click="openPublish"
      >
        发布新版本
      </button>
      <button
        v-if="!asset.archivedAt"
        type="button"
        class="btn btn-sm"
        @click="editModalOpen = true"
      >
        编辑属性
      </button>
      <button
        v-if="!asset.archivedAt"
        type="button"
        class="btn btn-sm"
        @click="
          archiveModal.error = '';
          archiveModal.open = true;
        "
      >
        归档
      </button>
    </div>
  </div>

  <!-- Prototype 2-Pane Detail Layout -->
  <div class="detail-grid">
    <!-- Left 252px Sidebar -->
    <aside class="ver-sidebar">
      <div class="between" style="padding: 4px 8px 8px">
        <span class="xs fw6 muted">草稿与版本历史</span>
        <span class="xs muted">{{ versions.length }} 个版本</span>
      </div>

      <div
        v-if="!asset.archivedAt && currentDraft"
        class="ver-item"
        :class="{ active: selectedMode === 'draft' }"
        @click="
          selectedMode = 'draft';
          showDiff = false;
        "
      >
        <div class="between">
          <span class="fw6 small">✎ 编辑中草稿</span>
          <span class="pill pill-blue">草稿</span>
        </div>
        <div class="xs muted" style="margin-top: 4px">
          修改后可发布为 v{{ latestVersionNum + 1 }}
        </div>
      </div>
      <div
        v-else-if="!asset.archivedAt"
        class="xs muted"
        style="padding: 6px 10px"
      >
        尚无草稿
      </div>

      <div
        v-for="v in versions"
        :key="v.versionID"
        class="ver-item"
        :class="{
          active: selectedMode === 'version' && selectedVerNum === v.number,
        }"
        @click="selectVersion(v.number)"
      >
        <div class="between">
          <span class="fw6 mono">v{{ v.number }}</span>
          <span class="xs muted">{{ formatShortTime(v.publishedAt) }}</span>
        </div>
        <div
          v-if="
            v.number === latestVersionNum ||
            (activeCountByVer[v.number] ?? 0) > 0
          "
          class="row"
          style="margin-top: 5px; flex-wrap: wrap; gap: 4px"
        >
          <span v-if="v.number === latestVersionNum" class="pill pill-gray">
            最新
          </span>
          <span
            v-if="(activeCountByVer[v.number] ?? 0) > 0"
            class="pill pill-green"
          >
            {{ activeCountByVer[v.number] }} 个线上引用
          </span>
        </div>
        <div
          class="xs muted"
          style="
            margin-top: 4px;
            white-space: nowrap;
            overflow: hidden;
            text-overflow: ellipsis;
          "
        >
          {{ v.commitMessage || "无提交说明" }}
        </div>
        <div v-if="!asset.archivedAt" class="ver-hover-act" @click.stop>
          <button
            type="button"
            class="btn btn-xs"
            @click="createDraftFrom(v.number)"
          >
            克隆到草稿
          </button>
          <button
            v-if="v.number !== latestVersionNum"
            type="button"
            class="btn btn-xs btn-ghost"
            @click="openCompareWithLatest(v.number)"
          >
            对比新版
          </button>
        </div>
      </div>
    </aside>

    <!-- Right Main Canvas -->
    <section class="detail-main">
      <div v-if="error" class="alert alert-red" role="alert">{{ error }}</div>

      <!-- Draft Editor Mode -->
      <template v-if="selectedMode === 'draft'">
        <div v-if="!currentDraft" class="card" style="padding: 20px">
          <div class="fw6 small" style="margin-bottom: 6px">尚无草稿</div>
          <div class="xs muted" style="margin-bottom: 12px">
            点击下方按钮新建空白草稿或从已发布版本克隆。
          </div>
          <button
            type="button"
            class="btn btn-sm btn-dark"
            :disabled="Boolean(asset.archivedAt)"
            @click="createDraftFrom(selectedVerNum ?? undefined)"
          >
            + 新建草稿
          </button>
        </div>

        <template v-else>
          <div class="between" style="flex-wrap: wrap">
            <div>
              <div class="fw6" style="font-size: 16px">
                编辑新版本草稿（将发布为 v{{ latestVersionNum + 1 }}）
              </div>
              <div class="xs muted">
                纯静态公共段落，禁止包含 <code v-pre>{{ 变量 }}</code>
                或嵌套其他片段；发布后不会改写已锁旧版本的 Prompt
              </div>
            </div>
            <div class="row">
              <button
                type="button"
                class="btn btn-sm"
                :disabled="saving || Boolean(asset.archivedAt)"
                @click="saveDraft"
              >
                {{ saving ? "保存中..." : "保存草稿" }}
              </button>
              <button
                type="button"
                class="btn btn-sm btn-ghost"
                :disabled="Boolean(asset.archivedAt)"
                @click="deleteCurrentDraft"
              >
                删除草稿
              </button>
              <button
                type="button"
                class="btn btn-sm btn-dark"
                :disabled="hasIllegalMustache || Boolean(asset.archivedAt)"
                @click="openPublish"
              >
                发布新版本
              </button>
            </div>
          </div>

          <div v-if="hasIllegalMustache" class="alert alert-red">
            公共片段必须是纯静态文本，禁止包含 <code v-pre>{{ 变量 }}</code>
            或嵌套引用其他片段。
          </div>

          <div class="col" style="max-width: 280px">
            <label class="xs fw6 muted" for="snp-cat">分类（category）</label>
            <input
              id="snp-cat"
              v-model="draftSource.category"
              class="input"
              placeholder="例如 guidelines / safety / format"
              @input="dirty = true"
            />
          </div>

          <textarea
            id="snp-content"
            v-model="draftSource.content"
            aria-label="片段正文"
            class="pg-editor"
            :class="{ 'input-err': hasIllegalMustache }"
            style="min-height: 240px"
            placeholder="编写可被多个 Prompt 引用的公共文本片段..."
            @input="dirty = true"
          />
        </template>
      </template>

      <!-- Diff Mode -->
      <template v-else-if="showDiff && selectedVersion && diffHtmlContent">
        <div class="between">
          <div class="fw6" style="font-size: 15px">
            版本对比：v{{ selectedVersion.number }} → 最新 v{{
              latestVersionNum
            }}
          </div>
          <div class="row">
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
            <button type="button" class="btn btn-xs" @click="showDiff = false">
              返回版本内容
            </button>
          </div>
        </div>
        <div class="diff-wrap diff" v-html="diffHtmlContent" />
      </template>

      <!-- Published Version Mode (Prototype Exact) -->
      <template
        v-else-if="selectedVersion && selectedVersion.kind === 'snippet'"
      >
        <div class="between" style="align-items: flex-start; flex-wrap: wrap">
          <div>
            <div class="row" style="gap: 8px">
              <span style="font-size: 17px; font-weight: 700" class="mono">
                v{{ selectedVersion.number }}
              </span>
              <span
                class="pill"
                :class="
                  selectedVersion.number === latestVersionNum
                    ? 'pill-gray'
                    : 'pill-amber'
                "
              >
                {{
                  selectedVersion.number === latestVersionNum
                    ? "最新版本"
                    : "历史不可变版本"
                }}
              </span>
              <span class="small muted">
                发布于 {{ formatShortTime(selectedVersion.publishedAt) }}
              </span>
            </div>
            <div class="small muted" style="margin-top: 2px">
              {{ selectedVersion.snippetPayload.commitMessage || "无提交说明" }}
            </div>
          </div>

          <div class="seg" role="tablist">
            <button
              type="button"
              class="seg-btn"
              :class="{ active: activeTab === 'content' }"
              @click="activeTab = 'content'"
            >
              版本正文
            </button>
            <button
              type="button"
              class="seg-btn"
              :class="{ active: activeTab === 'dependents' }"
              @click="activeTab = 'dependents'"
            >
              受影响的 Prompt ({{ dependents?.activeItems.length ?? 0 }})
            </button>
          </div>
        </div>

        <!-- Tab 1: Pure White Immutable Content Card (Prototype Exact) -->
        <div
          v-if="activeTab === 'content'"
          class="card"
          style="overflow: hidden"
        >
          <div
            class="between"
            style="
              padding: 10px 16px;
              border-bottom: 1px solid var(--border);
              background: var(--bg);
            "
          >
            <span class="xs fw6 muted">
              不可变静态正文（只读 ·
              {{ selectedVersion.snippetPayload.category }}）
            </span>
            <button
              type="button"
              class="btn btn-xs"
              @click="copyText(selectedVersion.snippetPayload.content)"
            >
              复制内容
            </button>
          </div>
          <div
            style="
              padding: 16px;
              font-family: var(--mono);
              font-size: 13px;
              line-height: 1.75;
              white-space: pre-wrap;
              word-break: break-word;
            "
          >
            {{ selectedVersion.snippetPayload.content }}
          </div>
        </div>

        <!-- Tab 2: Dependents -->
        <template v-else>
          <div v-if="isTenantShared" class="alert alert-blue">
            仅展示你有权限查看的项目引用情况（无权项目已自动裁剪）。
          </div>

          <div class="card" aria-label="当前引用" style="overflow: hidden">
            <div
              class="between"
              style="padding: 12px 16px; border-bottom: 1px solid var(--border)"
            >
              <span class="fw6 small">
                正在线上活跃环境使用（{{
                  dependents?.activeItems.length ?? 0
                }}）
              </span>
              <span class="xs muted">
                对应 staging / preview / production 活跃指针
              </span>
            </div>
            <table v-if="dependents?.activeItems.length">
              <thead>
                <tr>
                  <th>Prompt</th>
                  <th>活跃环境</th>
                  <th>引用别名</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="(d, idx) in dependents.activeItems" :key="idx">
                  <td class="fw6 small">
                    {{ d.promptName }}
                    <span class="xs mono muted">v{{ d.promptVersion }}</span>
                  </td>
                  <td>
                    <div class="row" style="gap: 4px; flex-wrap: wrap">
                      <span
                        v-for="a in d.aliases"
                        :key="a"
                        class="pill"
                        :class="envPillClass(a)"
                      >
                        {{ a }} ({{ envLabel(a) }})
                      </span>
                    </div>
                  </td>
                  <td class="mono small muted">{{ d.snippetAlias }}</td>
                </tr>
              </tbody>
            </table>
            <div v-else class="small muted" style="padding: 16px">
              当前没有活跃环境引用此片段。
            </div>
          </div>

          <div class="card" aria-label="历史引用" style="overflow: hidden">
            <div
              class="between"
              style="padding: 12px 16px; border-bottom: 1px solid var(--border)"
            >
              <span class="fw6 small">
                仅历史版本引用（{{ dependents?.historicalItems.length ?? 0 }}）
              </span>
              <span class="xs muted">不影响线上运行</span>
            </div>
            <table v-if="dependents?.historicalItems.length">
              <tbody>
                <tr v-for="(d, idx) in dependents.historicalItems" :key="idx">
                  <td class="small">
                    {{ d.promptName }}
                    <span class="xs mono muted">v{{ d.promptVersion }}</span>
                  </td>
                  <td class="mono xs muted" style="text-align: right">
                    {{ d.snippetAlias }}
                  </td>
                </tr>
              </tbody>
            </table>
            <div v-else class="small muted" style="padding: 16px">
              无仅历史版本引用。
            </div>
          </div>
        </template>
      </template>
    </section>
  </div>

  <!-- Publish Modal -->
  <Modal
    :open="publishModal.open"
    :title="`发布「${asset.name}」v${latestVersionNum + 1}`"
    @close="publishModal.open = false"
  >
    <div v-if="publishModal.error" class="alert alert-red" role="alert">
      {{ publishModal.error }}
    </div>
    <div class="col">
      <label class="xs fw6 muted" for="snp-pub-msg">提交说明</label>
      <input
        id="snp-pub-msg"
        v-model="publishModal.commitMessage"
        class="input"
        placeholder="例如：补充新的合规要求..."
      />
    </div>
    <label class="row small" style="cursor: pointer">
      <input v-model="publishModal.deleteDraftAfterPublish" type="checkbox" />
      <span>发布后删除草稿</span>
    </label>
    <div class="xs muted">
      发布新版本不会自动覆盖已锁版本的历史 Prompt，各 Prompt 可在 Playground
      中按需一键升级。
    </div>
    <template #footer>
      <span />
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
          确认
        </button>
      </div>
    </template>
  </Modal>

  <!-- Edit Metadata -->
  <AssetModal
    :open="editModalOpen"
    kind="snippet"
    :asset="asset"
    :submit="handleEditMetadata"
    @close="editModalOpen = false"
  />

  <!-- Archive Confirmation -->
  <Modal
    :open="archiveModal.open"
    :title="`归档「${asset.name}」`"
    @close="archiveModal.open = false"
  >
    <div v-if="archiveModal.error" class="alert alert-red" role="alert">
      {{ archiveModal.error }}
    </div>
    <div class="alert alert-warn">
      <b>归档操作不可逆</b>：归档后将无法恢复，且后续新建 Prompt
      版本不能再引用此片段。
    </div>
    <div class="small">
      已经发布并上线的历史 Prompt
      会继续正常读取旧版本片段，<b>不会破坏线上服务</b>。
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
