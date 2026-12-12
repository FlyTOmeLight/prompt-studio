<script setup lang="ts">
import { ref, onMounted } from "vue";
import { client, describe, allPages, type Scope } from "../api/client";
import { changeRole, type Editor } from "../views/editor";
import type { Asset, ChatMessage } from "../types/prompt";
const { form, asset, scope } = defineProps<{
  form: Editor;
  asset: Asset;
  scope: Scope;
}>();

// A directory may contain hundreds of snippets. Resolve only the chosen
// version instead of requesting every published payload on editor startup.
const choices = ref<
  { name: string; id: string; version: number; scope: Scope }[]
>([]);
const warning = ref("");
const picking = ref(false);
async function load() {
  const scopes = scope.project ? [scope, { ...scope, project: "" }] : [scope];
  for (const s of scopes) {
    try {
      const api = client(s);
      const snippets = await allPages((cursor) =>
        api.list({ kind: "snippet", cursor, limit: 100 }),
      );
      for (const a of snippets.filter((item) => item.latestVersion)) {
        choices.value.push({
          name:
            a.name +
            " · v" +
            a.latestVersion +
            " · " +
            (s.project || "租户共享"),
          id: a.id,
          version: a.latestVersion,
          scope: s,
        });
      }
    } catch (e) {
      warning.value = describe(e);
    }
  }
}
async function pick(row: Editor["refs"][number], e: Event) {
  const select = e.target as HTMLSelectElement;
  const choice = choices.value.find((c) => c.id === select.value);
  select.value = "";
  if (!choice) return;
  picking.value = true;
  try {
    const v = await client(choice.scope)
      .asset(choice.id)
      .version(choice.version);
    row.artifactURI = v.versionURI;
  } catch (e) {
    warning.value = describe(e);
  } finally {
    picking.value = false;
  }
}
onMounted(() => {
  if (asset.kind === "prompt") load();
});
function role(index: number, event: Event) {
  changeRole(
    form,
    index,
    (event.target as HTMLSelectElement).value as ChatMessage["role"],
  );
}
</script>
<template>
  <section class="panel stack">
    <template v-if="asset.kind === 'snippet'">
      <label>片段分类<input v-model="form.category" maxlength="64" /></label>
      <label>片段正文<textarea rows="14" v-model="form.content" /></label>
    </template>
    <template v-else>
      <div class="row">
        <h2>{{ asset.promptType === "text" ? "文本模板" : "消息序列" }}</h2>
        <code class="muted end">mustache-strict/v1</code>
      </div>
      <textarea
        v-if="asset.promptType === 'text'"
        class="code"
        aria-label="文本模板"
        v-model="form.template"
        rows="9"
        placeholder="输入文本，使用双花括号插入变量和片段"
      />
      <template v-else>
        <div v-for="(m, i) in form.messages" :key="i" class="group stack">
          <div class="row">
            <select
              aria-label="消息角色"
              :value="m.role"
              @change="role(i, $event)"
            >
              <option
                v-for="role in ['system', 'user', 'assistant', 'placeholder']"
                :key="role"
              >
                {{ role }}
              </option>
            </select>
            <button
              class="end"
              v-if="i"
              @click="
                form.messages.splice(i - 1, 0, ...form.messages.splice(i, 1))
              "
            >
              上移
            </button>
            <button
              :disabled="form.messages.length === 1"
              @click="form.messages.splice(i, 1)"
            >
              移除
            </button>
          </div>
          <div v-if="m.role === 'placeholder'" class="row">
            <input
              aria-label="占位符名称"
              placeholder="history"
              v-model.trim="m.name"
            /><label class="check"
              ><input type="checkbox" v-model="m.required" />必填</label
            >
          </div>
          <textarea
            v-else
            v-model="m.template"
            aria-label="消息模板"
            rows="3"
          />
        </div>
        <button @click="form.messages.push({ role: 'user', template: '' })">
          ＋ 添加消息
        </button></template
      >
      <small class="muted" v-pre>变量 {{ name }}　片段 {{> rules}}</small>
      <div class="row">
        <h3>片段引用</h3>
        <button
          class="end"
          @click="form.refs.push({ alias: '', artifactURI: '' })"
        >
          ＋ 添加引用
        </button>
      </div>
      <small class="alert" v-if="warning"
        >无法加载部分片段，可手动填写版本 URI。{{ warning }}</small
      >
      <div v-for="(r, i) in form.refs" :key="i" class="group stack">
        <div class="row">
          <input
            placeholder="别名"
            aria-label="片段别名"
            v-model.trim="r.alias"
          />
          <select
            aria-label="快速选择片段"
            value=""
            :disabled="picking"
            @change="pick(r, $event)"
          >
            <option value="">选择最新版本</option>
            <option v-for="c in choices" :key="c.id" :value="c.id">
              {{ c.name }}
            </option>
          </select>
          <button @click="form.refs.splice(i, 1)">移除</button>
        </div>
        <input
          aria-label="artifactURI"
          :disabled="picking"
          v-model.trim="r.artifactURI"
          placeholder="artifact://…/versions/…"
        />
      </div>
      <label
        >变量定义 · variablesSchema<textarea
          aria-label="variablesSchema"
          rows="6"
          v-model="form.schema"
        />
      </label>
      <label v-if="asset.promptType === 'chat'"
        >输出结构 · outputSchema<textarea
          aria-label="outputSchema"
          rows="4"
          v-model="form.output"
          placeholder="可选，JSON 对象"
        />
      </label>
      <details>
        <summary>推荐模型参数 · recommendedModel</summary>
        <div class="row pad">
          <label v-for="key in ['temperature', 'topP', 'maxTokens']" :key="key"
            >{{ key }}
            <input
              type="number"
              v-model.number="form.model[key]"
              :min="key === 'maxTokens' ? 1 : 0"
              :max="key === 'temperature' ? 2 : key === 'topP' ? 1 : undefined"
              :step="key === 'maxTokens' ? 1 : 0.01"
          /></label>
        </div>
      </details>
    </template>
  </section>
</template>
