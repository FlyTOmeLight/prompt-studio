<script setup lang="ts">
import { onMounted, ref } from "vue";
import { allPages, describe, type AssetApi } from "../api/client";
import { json, pretty, source, type Editor } from "./editor";
import type {
  Asset,
  PlaygroundCell,
  PlaygroundTarget,
  RenderedMessage,
} from "../types/prompt";

const { api, asset, editor } = defineProps<{
  api: AssetApi;
  asset: Asset;
  editor?: Editor;
}>();
const options = ref<
  { label: string; key: string; target?: PlaygroundTarget }[]
>([]);
const first = ref(""),
  second = ref(""),
  model = ref(""),
  other = ref(""),
  temp = ref<number | "">("");
const variables = ref("{}"),
  userInput = ref(""),
  placeholders = ref("{}");
const busy = ref(true),
  error = ref(""),
  cells = ref<PlaygroundCell[]>([]);
onMounted(async () => {
  try {
    const [versions, drafts] = await Promise.all([
      allPages(api.versions),
      allPages(api.drafts),
    ]);
    options.value = [
      ...(editor ? [{ label: "当前编辑（未保存）", key: "inline" }] : []),
      ...versions.map((v) => ({
        key: "v" + v.number,
        label: "v" + v.number,
        target: { assetID: asset.id, versionNumber: v.number },
      })),
      ...drafts.map((d) => ({
        key: "d" + d.draftID,
        label: "草稿 " + d.draftID.slice(0, 8) + " · r" + d.revision,
        target: { assetID: asset.id, draftID: d.draftID },
      })),
    ];
    first.value = options.value[0]?.key ?? "";
  } catch (e) {
    error.value = describe(e);
  } finally {
    busy.value = false;
  }
});
function target(key: string): PlaygroundTarget {
  const option = options.value.find((o) => o.key === key)!;
  if (option.target) return { ...option.target, label: option.label };
  const promptSource = editor && source(editor, asset).promptSource;
  if (!promptSource) throw Error("当前草稿不可用");
  return {
    label: option.label,
    promptType: promptSource.promptType,
    promptSource,
  };
}
async function run() {
  busy.value = true;
  error.value = "";
  cells.value = [];
  try {
    const names = [model.value, other.value].filter(Boolean);
    if (!names.length && temp.value !== "")
      throw Error("指定温度时请填写模型名称");
    const out = await api.runPlayground({
      targets: [first.value, second.value].filter(Boolean).map(target),
      models: names.map((model) => ({
        model,
        temperature: temp.value === "" ? undefined : temp.value,
      })),
      variables: json(variables.value, "变量"),
      userInput: userInput.value,
      placeholders:
        asset.promptType === "chat"
          ? (json(placeholders.value, "消息占位符") as Record<
              string,
              RenderedMessage[]
            >)
          : undefined,
    });
    cells.value = out.cells;
  } catch (e) {
    error.value = describe(e);
  } finally {
    busy.value = false;
  }
}
</script>
<template>
  <div class="stack">
    <form class="panel stack" @submit.prevent="run">
      <h2>对比调试</h2>
      <fieldset class="stack" :disabled="busy">
        <div class="row">
          <label
            >目标版本<select required v-model="first">
              <option v-for="o in options" :key="o.key" :value="o.key">
                {{ o.label }}
              </option>
            </select></label
          >
          <label
            >对比版本<select v-model="second">
              <option value="">不对比</option>
              <option
                v-for="o in options"
                :key="o.key"
                :value="o.key"
                :disabled="o.key === first"
              >
                {{ o.label }}
              </option>
            </select></label
          >
        </div>
        <div class="row">
          <label
            >模型<input v-model.trim="model" placeholder="服务默认模型"
          /></label>
          <label
            >对比模型<input v-model.trim="other" placeholder="可选"
          /></label>
          <label
            >温度<input
              type="number"
              min="0"
              max="2"
              step="any"
              v-model.number="temp"
              placeholder="默认"
          /></label>
        </div>
        <div class="row">
          <label>变量 JSON<textarea rows="3" v-model="variables" /></label>
          <label v-if="asset.promptType === 'text'"
            >用户输入<textarea
              rows="3"
              v-model="userInput"
              placeholder="追加到系统提示之后"
            />
          </label>
          <label v-else
            >消息占位符 JSON<textarea rows="3" v-model="placeholders" />
          </label>
        </div>
        <div class="row">
          <span class="muted" v-if="!busy && !first"
            >请先新建草稿或发布版本。</span
          >
          <button class="primary end" :disabled="!first || first === second">
            {{ busy ? "准备中…" : "运行对比" }}
          </button>
        </div>
      </fieldset>
    </form>
    <p v-if="error" class="alert" role="alert">{{ error }}</p>
    <div class="matrix" aria-live="polite">
      <article class="panel stack" v-for="(c, i) in cells" :key="i">
        <div class="row">
          <h2>{{ c.targetLabel }}</h2>
          <code>{{ c.model }}</code
          ><span class="muted end">{{ c.latencyMs }} ms</span>
        </div>
        <p class="alert" v-if="c.error">{{ c.error }}</p>
        <template v-else>
          <pre>{{ c.output || "（空输出）" }}</pre>
          <div class="muted">
            输入 {{ c.promptTokens }} · 输出 {{ c.completionTokens }} · 合计
            {{ c.totalTokens }} tokens · {{ c.finishReason }}
          </div></template
        >
        <details v-if="c.renderedMessages">
          <summary>查看请求消息</summary>
          <pre>{{ pretty(c.renderedMessages) }}</pre>
        </details>
      </article>
    </div>
  </div>
</template>
<style scoped>
.matrix {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 14px;
}
article:only-child {
  grid-column: 1/-1;
}
@media (max-width: 850px) {
  .matrix {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
