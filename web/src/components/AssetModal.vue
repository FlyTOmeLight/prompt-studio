<script setup lang="ts">
import { reactive, ref, watch } from "vue";
import { describe } from "../api/client";
import type {
  Asset,
  Kind,
  Metadata,
  NewAsset,
  PromptType,
} from "../types/prompt";
import Modal from "./Modal.vue";

const props = defineProps<{
  open: boolean;
  kind: Kind;
  asset?: Asset | null;
  scopeLabel?: string;
  submit: (payload: NewAsset | Partial<Metadata>) => Promise<void>;
}>();

const emit = defineEmits<{ close: [] }>();

const form = reactive({
  name: "",
  description: "",
  promptType: "text" as PromptType,
  labelsText: "",
  prodRequireAdmin: false,
  prodRequireEval: false,
});
const busy = ref(false);
const error = ref("");

watch(
  () => [props.open, props.asset, props.kind] as const,
  ([open, asset]) => {
    if (!open) return;
    error.value = "";
    if (asset) {
      form.name = asset.name;
      form.description = asset.description ?? "";
      form.promptType = asset.promptType ?? "text";
      form.labelsText = Object.entries(asset.labels ?? {})
        .map(([k, v]) => `${k}=${v}`)
        .join(", ");
      form.prodRequireAdmin = asset.prodRequireAdmin;
      form.prodRequireEval = asset.prodRequireEval;
    } else {
      form.name = "";
      form.description = "";
      form.promptType = "text";
      form.labelsText = "";
      form.prodRequireAdmin = false;
      form.prodRequireEval = false;
    }
  },
  { immediate: true },
);

function parseLabels(raw: string): Record<string, string> {
  const labels: Record<string, string> = {};
  for (const part of raw
    .split(/[\n,]/)
    .map((s) => s.trim())
    .filter(Boolean)) {
    const idx = part.indexOf("=");
    if (idx <= 0) {
      throw new Error(`标签格式无效："${part}"，请使用 key=value`);
    }
    labels[part.slice(0, idx).trim()] = part.slice(idx + 1).trim();
  }
  return labels;
}

async function onSubmit() {
  const name = form.name.trim();
  if (!name) {
    error.value = "请填写名称";
    return;
  }
  let labels: Record<string, string>;
  try {
    labels = parseLabels(form.labelsText);
  } catch (e) {
    error.value = describe(e);
    return;
  }
  busy.value = true;
  error.value = "";
  try {
    if (props.asset) {
      await props.submit({
        name,
        description: form.description.trim(),
        labels,
        prodRequireAdmin: form.prodRequireAdmin,
        ...(props.kind === "prompt"
          ? { prodRequireEval: form.prodRequireEval }
          : {}),
      });
    } else if (props.kind === "prompt") {
      await props.submit({
        kind: "prompt",
        promptType: form.promptType,
        name,
        description: form.description.trim(),
        labels,
        prodRequireAdmin: form.prodRequireAdmin,
        prodRequireEval: form.prodRequireEval,
      });
    } else {
      await props.submit({
        kind: "snippet",
        name,
        description: form.description.trim(),
        labels,
        prodRequireAdmin: form.prodRequireAdmin,
      });
    }
    emit("close");
  } catch (e) {
    error.value = describe(e);
  } finally {
    busy.value = false;
  }
}

const modalTitle = () => {
  if (props.asset) {
    return props.kind === "prompt" ? "编辑 Prompt 属性" : "编辑公共片段属性";
  }
  return props.kind === "prompt" ? "新建 Prompt" : "新建公共片段";
};
</script>

<template>
  <Modal :open="open" :title="modalTitle()" @close="emit('close')">
    <div v-if="error" class="alert alert-red" role="alert">{{ error }}</div>

    <div v-if="!asset && scopeLabel" class="xs muted">
      当前创建位置：<strong style="color: var(--text)">{{ scopeLabel }}</strong>
    </div>

    <div v-if="!asset && kind === 'prompt'" class="col">
      <div class="small fw6">Prompt 类型</div>
      <div class="grid-2">
        <button
          type="button"
          class="opt-card"
          :class="{ selected: form.promptType === 'text' }"
          @click="form.promptType = 'text'"
        >
          <div class="fw6 small">Text（Agent 指令）</div>
          <div class="xs muted" style="margin-top: 3px">
            单段系统指令，适合绑定给 Agent 灰度与运行
          </div>
        </button>
        <button
          type="button"
          class="opt-card"
          :class="{ selected: form.promptType === 'chat' }"
          @click="form.promptType = 'chat'"
        >
          <div class="fw6 small">Chat（对话模板）</div>
          <div class="xs muted" style="margin-top: 3px">
            多角色消息、历史占位符与结构化 Output Schema
          </div>
        </button>
      </div>
    </div>

    <div class="col">
      <label class="small fw6" for="asset-name">名称</label>
      <input
        id="asset-name"
        v-model="form.name"
        class="input"
        :placeholder="
          kind === 'prompt'
            ? '例如 Support.Assistant 或 CodingAgent.System'
            : '例如 Security.Guardrail'
        "
      />
    </div>

    <div class="col">
      <label class="small fw6" for="asset-desc">用途说明</label>
      <input
        id="asset-desc"
        v-model="form.description"
        class="input"
        placeholder="一句话描述该资产的业务职责"
      />
    </div>

    <div class="col">
      <label class="small fw6" for="asset-labels"
        >标签（可选，key=value）</label
      >
      <input
        id="asset-labels"
        v-model="form.labelsText"
        class="input mono"
        placeholder="team=support, domain=billing"
      />
    </div>

    <div v-if="kind === 'prompt'" class="col" style="gap: 8px">
      <label class="row small" style="cursor: pointer">
        <input v-model="form.prodRequireAdmin" type="checkbox" />
        <span>更新生产环境需要管理员确认</span>
      </label>
      <label class="row small" style="cursor: pointer">
        <input v-model="form.prodRequireEval" type="checkbox" />
        <span>生产提升需要通过评测</span>
      </label>
    </div>

    <template #footer>
      <span class="xs muted">
        {{
          !asset && kind === "prompt"
            ? "创建后将自动初始化草稿并进入 Playground"
            : ""
        }}
      </span>
      <div class="row">
        <button type="button" class="btn" @click="emit('close')">取消</button>
        <button
          type="button"
          class="btn btn-dark"
          :disabled="busy"
          @click="onSubmit"
        >
          {{ busy ? "提交中..." : asset ? "保存修改" : "创建" }}
        </button>
      </div>
    </template>
  </Modal>
</template>
