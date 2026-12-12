<script setup lang="ts">
import { ref, computed, watch } from "vue";
import type { Editor } from "../views/editor";
import { json, pretty } from "../views/editor";
import type { RenderResult, RenderedMessage } from "../types/prompt";
import { describe, type AssetApi } from "../api/client";
const props = defineProps<{
  form: Editor;
  draftID: string;
  dirty: boolean;
  busy: boolean;
  api: AssetApi;
  save: () => Promise<void>;
}>();
const raw = ref(false),
  input = ref("{}"),
  error = ref(""),
  rendering = ref(false),
  output = ref<RenderResult>();
const values = ref<Record<string, string>>(Object.create(null)),
  history = ref<Record<string, string>>(Object.create(null));
const variables = computed(() => {
  try {
    const schema = json(props.form.schema, "variablesSchema");
    return Object.entries(schema.properties ?? {}).map(([key, s]) => ({
      key,
      type: String((s as { type?: string })?.type ?? "string"),
      required: Array.isArray(schema.required) && schema.required.includes(key),
    }));
  } catch {
    return [];
  }
});
const placeholders = computed(() =>
  props.form.messages.filter((m) => m.role === "placeholder"),
);
function quick() {
  return Object.fromEntries(
    variables.value
      .filter((v) => values.value[v.key])
      .map(({ type, key }) => {
        const v = values.value[key];
        if (type === "string") return [key, v];
        try {
          return [key, JSON.parse(v)];
        } catch {
          throw Error(key + " 需要 " + type + " 类型的 JSON 值");
        }
      }),
  );
}
function toggle() {
  try {
    if (!raw.value) input.value = pretty(quick());
    else {
      const vars = json(input.value, "variables");
      for (const { key } of variables.value)
        values.value[key] = Object.hasOwn(vars, key)
          ? typeof vars[key] === "string"
            ? vars[key]
            : pretty(vars[key])
          : "";
    }
    raw.value = !raw.value;
    error.value = "";
  } catch (e) {
    error.value = describe(e);
  }
}
let seq = 0;
watch(
  [() => props.form, values, history, input, raw],
  () => {
    seq++;
    output.value = undefined;
    error.value = "";
  },
  { deep: true, flush: "sync" },
);
async function render() {
  rendering.value = true;
  error.value = "";
  output.value = undefined;
  let id = ++seq;
  try {
    const vars = raw.value ? json(input.value, "variables") : quick();
    const messages: Record<string, RenderedMessage[]> = Object.create(null);
    for (const m of placeholders.value) {
      const text = history.value[m.name];
      if (!text?.trim()) continue;
      const parsed = JSON.parse(text);
      if (!Array.isArray(parsed)) throw Error(m.name + " 需要消息数组");
      messages[m.name] = parsed;
    }
    if (props.dirty) await props.save();
    id = seq;
    const result = await props.api.render({
      draftID: props.draftID,
      variables: vars,
      placeholders: placeholders.value.length ? messages : undefined,
    });
    if (id === seq) output.value = result;
  } catch (e) {
    if (id === seq) error.value = describe(e);
  } finally {
    rendering.value = false;
  }
}
</script>
<template>
  <section class="panel stack preview">
    <div class="row">
      <h2>渲染预览</h2>
      <button class="end" @click="toggle">
        {{ raw ? "快捷输入" : "原始 JSON" }}
      </button>
    </div>
    <textarea v-if="raw" rows="6" v-model="input" aria-label="变量 JSON" />
    <template v-else
      ><label v-for="v in variables" :key="v.key"
        >{{ v.key }}{{ v.required ? " *" : ""
        }}<input
          v-model="values[v.key]"
          :aria-label="'变量 ' + v.key"
          :placeholder="v.type"
      /></label>
      <p v-if="!variables.length" class="muted">
        在 variablesSchema 的 properties 中声明变量，这里会生成对应输入框。
      </p></template
    >
    <label v-for="(m, i) in placeholders" :key="i"
      >{{ m.name || "占位符" }}{{ m.required ? " *" : "" }} · 消息数组<textarea
        rows="3"
        v-model="history[m.name]"
        placeholder='[{"role":"user","content":"…"}]'
      />
    </label>
    <button class="primary" :disabled="busy || rendering" @click="render">
      {{ rendering ? "渲染中…" : dirty ? "保存并渲染" : "渲染" }}
    </button>
    <div role="alert" v-if="error" class="alert">{{ error }}</div>
    <template v-if="output"
      ><h3>渲染结果</h3>
      <pre>{{ output.systemPrompt ?? pretty(output.messages) }}</pre>
      <small>variablesDigest</small><code>{{ output.variablesDigest }}</code>
      <template v-if="output.manifest.snippetURIs?.length"
        ><small>snippetURIs</small
        ><code v-for="uri in output.manifest.snippetURIs" :key="uri">{{
          uri
        }}</code></template
      ></template
    >
  </section>
</template>
