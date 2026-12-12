<script setup lang="ts">
import { ref, onMounted, watch, computed } from "vue";
import {
  allPages,
  ApiError,
  describe,
  type AssetApi,
  type Scope,
} from "../api/client";
import type { Asset, Draft, DraftSummary } from "../types/prompt";
import { fields, source, emptySource, type Editor } from "./editor";
import Modal from "../components/Modal.vue";
import SourceEditor from "../components/SourceEditor.vue";
import Playground from "./Playground.vue";
import Preview from "../components/Preview.vue";
const showPlayground = ref(false);
const { asset, scope, api } = defineProps<{
  asset: Asset;
  scope: Scope;
  api: AssetApi;
}>();
const emit = defineEmits<{ published: [] }>();
const dirty = defineModel<boolean>("dirty", { required: true });
const drafts = ref<DraftSummary[]>([]),
  active = ref<Draft>(),
  form = ref<Editor>(),
  baseline = ref("");
const busy = ref(false),
  error = ref(""),
  notice = ref(""),
  conflict = ref(false);
const modal = ref<"新建草稿" | "删除草稿" | "发布版本">();
const clone = ref<number | "">(""),
  category = ref("general"),
  content = ref(""),
  commit = ref(""),
  remove = ref(false);
const saved = computed(() => JSON.stringify(form.value));
watch(saved, (v) => (dirty.value = !!v && v !== baseline.value), {
  flush: "sync",
});
function setDraft(d?: Draft) {
  active.value = d;
  form.value = d ? fields(d) : undefined;
  baseline.value = saved.value || "";
  dirty.value = false;
  conflict.value = false;
  if (d)
    drafts.value = [
      d,
      ...drafts.value.filter((item) => item.draftID !== d.draftID),
    ];
}
async function run(fn: () => Promise<void>) {
  busy.value = true;
  error.value = "";
  try {
    await fn();
  } catch (e) {
    error.value = describe(e);
    if (
      e instanceof ApiError &&
      e.status === 409 &&
      e.code === "RevisionConflict"
    ) {
      conflict.value = true;
      modal.value = undefined;
    }
  } finally {
    busy.value = false;
  }
}
async function load() {
  drafts.value = await allPages(api.drafts);
  const selected =
    drafts.value.find((d) => d.draftID === active.value?.draftID) ??
    drafts.value[0];
  setDraft(selected ? await api.draft(selected.draftID) : undefined);
}
onMounted(() => run(load));
function canLeave() {
  return !dirty.value || confirm("丢弃未保存的草稿修改？");
}
function select(e: Event) {
  const el = e.target as HTMLSelectElement,
    key = el.value;
  el.value = active.value?.draftID || "";
  if (canLeave())
    run(async () => {
      setDraft(await api.draft(key));
      notice.value = "";
    });
}
function show(name: typeof modal.value) {
  if (name === "新建草稿" && !canLeave()) return;
  modal.value = name;
  error.value = "";
  clone.value = "";
  content.value = "";
  commit.value = "";
  remove.value = false;
}
async function save() {
  if (!form.value || !active.value) return;
  const d = active.value;
  const result = await api.save(
    d.draftID,
    d.revision,
    source(form.value, asset),
  );
  setDraft(result);
  notice.value = "已保存 · r" + result.revision;
}
async function savePreview() {
  await run(save);
  if (error.value) throw Error(error.value);
}
async function submit() {
  const d = active.value;
  if (modal.value === "新建草稿") {
    const data =
      clone.value === ""
        ? emptySource(asset, category.value, content.value)
        : { sourceVersionNumber: clone.value };
    setDraft(await api.createDraft(data));
    notice.value = "";
  } else if (d && modal.value === "删除草稿") {
    await api.deleteDraft(d.draftID, d.revision);
    modal.value = undefined;
    setDraft();
    notice.value = "草稿已删除";
    await load();
  } else if (d && modal.value === "发布版本") {
    const result = await api.publish({
      draftID: d.draftID,
      expectedDraftRevision: d.revision,
      commitMessage: commit.value,
      deleteDraftAfterPublish: remove.value,
    });
    notice.value =
      `已发布 v${result.version.number}` +
      (result.draftRetained
        ? " · 草稿已保留（" + result.draftRetainedReason + "）"
        : "");
    modal.value = undefined;
    emit("published");
    if (
      !result.draftRetained ||
      result.draftRetainedReason !== "DeleteNotRequested"
    ) {
      setDraft();
      await load();
    }
  }
  modal.value = undefined;
}
</script>
<template>
  <div class="stack">
    <div class="row">
      <select
        v-if="active"
        aria-label="当前草稿"
        :disabled="busy"
        :value="active.draftID"
        @change="select"
      >
        <option v-for="d in drafts" :value="d.draftID" :key="d.draftID">
          {{ d.draftID.slice(0, 10) }} · r{{ d.revision }} · {{ d.createdBy }}
        </option>
      </select>
      <span v-if="dirty" class="pill amber">未保存</span>
      <button :disabled="busy" @click="canLeave() && run(load)">刷新</button>
      <template v-if="!asset.archivedAt"
        ><button :disabled="busy" @click="show('新建草稿')">＋ 新建草稿</button>
        <template v-if="active"
          ><button :disabled="busy" class="end" @click="show('删除草稿')">
            删除草稿
          </button>
          <button :disabled="busy || !dirty" @click="run(save)">
            保存草稿
          </button>
          <button
            class="primary"
            :disabled="busy || dirty || conflict"
            @click="show('发布版本')"
          >
            发布版本
          </button></template
        ></template
      >
    </div>
    <div
      v-if="notice && !dirty"
      role="status"
      :class="notice.includes('保留') ? 'notice' : 'success'"
    >
      {{ notice }}
    </div>
    <div v-if="!modal && error" role="alert" class="alert">{{ error }}</div>
    <div v-if="conflict" class="notice">
      修订冲突（409）。本地编辑已保留，请复制修改后刷新草稿再合并。
    </div>
    <template v-if="active && form && asset.kind === 'prompt'">
      <button class="end" @click="showPlayground = !showPlayground">
        {{ showPlayground ? "收起调试" : "调试当前编辑" }}
      </button>
      <Playground
        v-if="showPlayground"
        :key="active.draftID"
        :api="api"
        :asset="asset"
        :editor="form"
      />
    </template>
    <fieldset
      v-if="active && form"
      :disabled="busy"
      :class="asset.kind === 'prompt' ? 'split' : ''"
    >
      <fieldset :disabled="!!asset.archivedAt">
        <SourceEditor :scope="scope" :asset="asset" :form="form" />
      </fieldset>
      <Preview
        v-if="asset.kind === 'prompt'"
        :key="active.draftID"
        :api="api"
        :save="savePreview"
        :form="form"
        :draftID="active.draftID"
        :dirty="dirty"
        :busy="busy"
      />
    </fieldset>
    <section v-else class="empty panel">
      <h2>{{ busy ? "加载草稿…" : "尚无草稿" }}</h2>
      <p v-if="!busy && !asset.archivedAt">
        新建草稿开始编辑，也可以从已发布的版本复制。
      </p>
    </section>
    <Modal
      v-if="modal"
      :title="modal"
      :busy="busy"
      :error="error"
      :danger="modal === '删除草稿'"
      @close="
        modal = undefined;
        error = '';
      "
      @submit="run(submit)"
    >
      <template v-if="modal === '新建草稿'">
        <label v-if="asset.latestVersion"
          >从版本复制<input
            type="number"
            min="1"
            :max="asset.latestVersion"
            v-model.number="clone"
            placeholder="留空创建全新草稿"
        /></label>
        <template v-if="asset.kind === 'snippet' && clone === ''"
          ><label
            >片段分类<input
              required
              v-model.trim="category"
              maxlength="64" /></label
          ><label
            >片段正文<textarea required rows="6" v-model="content" /></label
        ></template>
        <p v-else>
          {{
            clone ? "将复制 v" + clone + " 的源内容" : "创建空白草稿"
          }}，保存后可渲染或发布。
        </p>
      </template>
      <template v-else-if="modal === '发布版本'"
        ><p>{{ asset.name }} · r{{ active?.revision }}</p>
        <label
          >提交说明<textarea rows="3" maxlength="512" v-model="commit" />
        </label>
        <label class="check"
          ><input type="checkbox" v-model="remove" />发布后删除草稿</label
        ></template
      >
      <p v-else>
        确认永久删除草稿 {{ active?.draftID }}（r{{
          active?.revision
        }}）及未保存的修改？
      </p>
    </Modal>
  </div>
</template>
