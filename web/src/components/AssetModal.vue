<script setup lang="ts">
import { ref } from "vue";
import Modal from "./Modal.vue";
import { type Client, describe } from "../api/client";
import type { Kind, Asset, PromptType } from "../types/prompt";
const props = defineProps<{
  api: Client;
  kind: Kind;
  asset?: Asset;
  archive: boolean;
}>();
const emit = defineEmits<{ close: []; done: [asset: Asset] }>();
const name = ref(props.asset?.name || ""),
  description = ref(props.asset?.description || ""),
  requireEval = ref(props.asset?.prodRequireEval ?? false),
  admin = ref(props.asset?.prodRequireAdmin ?? false);
const labels = ref(JSON.stringify(props.asset?.labels ?? {}, null, 2));
const promptType = ref<PromptType>("text");
const busy = ref(false),
  error = ref("");
async function save() {
  busy.value = true;
  try {
    const { api, asset } = props;
    if (props.archive && asset) {
      emit("done", await api.asset(asset.id).archive());
      return;
    }
    const obj = JSON.parse(labels.value || "{}");
    if (
      !obj ||
      Array.isArray(obj) ||
      typeof obj !== "object" ||
      Object.values(obj).some((v) => typeof v !== "string")
    )
      throw Error("标签需使用字符串键值对");
    const data = {
      name: name.value,
      description: description.value,
      labels: obj,
      ...(props.kind === "prompt" &&
      requireEval.value !== (asset?.prodRequireEval ?? false)
        ? { prodRequireEval: requireEval.value }
        : {}),
    };
    emit(
      "done",
      asset
        ? await api.asset(asset.id).update({
            ...data,
            ...(admin.value !== asset.prodRequireAdmin
              ? { prodRequireAdmin: admin.value }
              : {}),
          })
        : await api.create(
            props.kind === "prompt"
              ? {
                  ...data,
                  prodRequireAdmin: admin.value,
                  kind: "prompt",
                  promptType: promptType.value,
                }
              : { ...data, prodRequireAdmin: admin.value, kind: "snippet" },
          ),
    );
  } catch (e) {
    error.value = describe(e);
  } finally {
    busy.value = false;
  }
}
</script>
<template>
  <Modal
    :title="
      archive
        ? '归档资产'
        : asset
          ? '编辑资产'
          : kind === 'prompt'
            ? '新建 Prompt'
            : '新建 Snippet'
    "
    :busy="busy"
    :error="error"
    :danger="archive"
    :confirm="archive ? '确认归档' : asset ? '保存修改' : '创建资产'"
    @close="$emit('close')"
    @submit="save"
  >
    <p v-if="archive">
      归档
      {{ asset?.name }} 后将停止编辑和发布。仍可通过「包含已归档」查看历史。
    </p>
    <template v-else>
      <label
        >资产名称<input
          v-model.trim="name"
          required
          pattern="[a-zA-Z0-9][a-zA-Z0-9._\-]{0,127}"
          maxlength="128"
          placeholder="support.reply"
          title="以字母或数字开头，可含 . _ -"
      /></label>
      <label v-if="!asset && kind === 'prompt'"
        >类型<select v-model="promptType">
          <option>text</option>
          <option>chat</option>
        </select></label
      >
      <label
        >描述<textarea rows="2" v-model="description" maxlength="1024" />
      </label>
      <label
        >标签 · JSON<textarea
          v-model="labels"
          placeholder='{"team":"support"}'
          rows="3"
        />
      </label>
      <label v-if="kind === 'prompt'" class="check"
        ><input type="checkbox" v-model="admin" />生产发布需要管理权限</label
      >
      <label v-if="kind === 'prompt'" class="check"
        ><input
          type="checkbox"
          v-model="requireEval"
        />生产提升需要通过评测</label
      >
    </template></Modal
  >
</template>
