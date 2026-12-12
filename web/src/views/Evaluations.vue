<script setup lang="ts">
import { ref, onMounted } from "vue";
import { describe, allPages, type AssetApi } from "../api/client";
import type { VersionSummary, EvalRun, GoldenEvalCase } from "../types/prompt";
import { pretty } from "./editor";
const { api } = defineProps<{ api: AssetApi }>();
const versions = ref<VersionSummary[]>([]),
  version = ref<number>(),
  baseline = ref<number>();
const model = ref(""),
  threshold = ref(1),
  mode = ref("inline"),
  cases = ref(""),
  uri = ref("");
const history = ref<EvalRun[]>([]),
  cursor = ref(""),
  selected = ref<EvalRun>();
const error = ref(""),
  busy = ref(false);
function sample() {
  cases.value = pretty([
    {
      id: "greeting",
      variables: { name: "Ada" },
      grader: "non_empty",
      userInput: "请用一句话回复。",
    },
  ]);
}
const percent = (value: number) => Number((value * 100).toFixed(2)) + "%";
async function execute(fn: () => Promise<void>) {
  busy.value = true;
  error.value = "";
  try {
    await fn();
  } catch (e) {
    error.value = describe(e);
  } finally {
    busy.value = false;
  }
}
async function load(more = false) {
  if (!version.value) return;
  if (!more) {
    history.value = [];
    cursor.value = "";
    selected.value = undefined;
  }
  const page = await api.listVersionEvals(version.value, cursor.value);
  history.value.push(...page.items);
  cursor.value = page.nextCursor ?? "";
}
onMounted(() =>
  execute(async () => {
    versions.value = await allPages(api.versions);
    version.value = versions.value[0]?.number;
    await load();
  }),
);
async function run() {
  if (!version.value) return;
  const inputs =
    mode.value === "inline"
      ? { cases: JSON.parse(cases.value) as GoldenEvalCase[] }
      : { datasetURI: uri.value };
  if ("cases" in inputs && !Array.isArray(inputs.cases))
    throw Error("请填写 JSON 数组");
  let result: EvalRun;
  try {
    result = await api.runGoldenEval(version.value, {
      ...inputs,
      model: model.value,
      baselineVersion: baseline.value,
      passThreshold: threshold.value,
    });
  } catch (e) {
    await load();
    throw e;
  }
  await load();
  selected.value = result;
}
async function detail(id: string) {
  selected.value = await api.getEvalRun(id);
}
</script>
<template>
  <div class="stack">
    <p v-if="error" class="alert" role="alert">{{ error }}</p>
    <p v-if="!version" class="panel muted">
      {{ busy ? "正在加载版本…" : "请先发布一个版本，再运行评测。" }}
    </p>
    <template v-else>
      <form class="panel stack" @submit.prevent="execute(run)">
        <div class="row">
          <h2>Golden Set 评测</h2>
          <span class="muted end">每次运行 1–100 条用例</span>
        </div>
        <fieldset class="stack" :disabled="busy">
          <div class="row">
            <label
              >评测版本<select
                v-model="version"
                @change="execute(() => load())"
              >
                <option v-for="v in versions" :key="v.number" :value="v.number">
                  v{{ v.number }}
                </option>
              </select></label
            >
            <label
              >基线版本<select v-model="baseline">
                <option :value="undefined">无基线</option>
                <option v-for="v in versions" :key="v.number" :value="v.number">
                  v{{ v.number }}
                </option>
              </select></label
            >
            <label
              >模型<input v-model.trim="model" placeholder="服务默认模型"
            /></label>
            <label
              >通过阈值（0–1）<input
                type="number"
                required
                min="0"
                max="1"
                step="any"
                v-model.number="threshold"
            /></label>
          </div>
          <div class="row">
            <select aria-label="用例来源" v-model="mode">
              <option value="inline">手动输入</option>
              <option value="dataset">数据集 URI</option>
            </select>
            <button type="button" v-if="mode === 'inline'" @click="sample">
              填入示例
            </button>
            <button class="primary end">
              {{ busy ? "处理中…" : "运行评测" }}
            </button>
          </div>
          <label v-if="mode === 'inline'"
            >用例 JSON<textarea
              v-model="cases"
              required
              rows="8"
              placeholder="输入 Golden Set 数组，或点击「填入示例」"
            />
          </label>
          <label v-else
            >数据集 URI<input
              required
              v-model.trim="uri"
              placeholder="artifact://租户/artifacts/eval-dataset/数据集/versions/版本"
          /></label>
        </fieldset>
      </form>
      <section class="panel stack">
        <div class="row">
          <h2>评测历史 · v{{ version }}</h2>
          <button class="end" :disabled="busy" @click="execute(() => load())">
            刷新
          </button>
        </div>
        <p v-if="!history.length" class="muted">
          {{ busy ? "正在查询…" : "此版本暂无评测记录。" }}
        </p>
        <div v-else class="scroll">
          <table>
            <thead>
              <tr>
                <th>时间</th>
                <th>模型</th>
                <th>状态</th>
                <th>通过率</th>
                <th>基线</th>
                <th>差值</th>
                <th>结果</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in history" :key="r.id">
                <td>{{ new Date(r.createdAt).toLocaleString() }}</td>
                <td>{{ r.summary.model }}</td>
                <td>
                  <span
                    class="pill"
                    :class="
                      r.status === 'passed'
                        ? 'green'
                        : r.status === 'running'
                          ? 'amber'
                          : 'red'
                    "
                    >{{ r.status }}</span
                  >
                </td>
                <td>{{ percent(r.summary.passRate) }}</td>
                <td>
                  {{
                    r.summary.baselinePassRate == null
                      ? "—"
                      : percent(r.summary.baselinePassRate)
                  }}
                </td>
                <td>
                  {{
                    r.summary.passRateDelta == null
                      ? "—"
                      : Number((r.summary.passRateDelta * 100).toFixed(2)) +
                        " 个百分点"
                  }}
                </td>
                <td>
                  <button :disabled="busy" @click="execute(() => detail(r.id))">
                    查看明细
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <button
          v-if="cursor"
          :disabled="busy"
          @click="execute(() => load(true))"
        >
          加载更多
        </button>
      </section>
      <section class="panel stack" v-if="selected" aria-label="评测明细">
        <div class="row">
          <h2>用例明细</h2>
          <code>{{ selected.id }}</code>
        </div>
        <p class="alert" v-if="selected.summary.error">
          {{ selected.summary.error }}
        </p>
        <p>
          通过 {{ selected.summary.passedCount }} · 失败
          {{ selected.summary.failedCount }} · 错误
          {{ selected.summary.errorCount }} · 阈值
          {{ percent(selected.summary.passThreshold) }}
        </p>
        <article
          class="stack"
          v-for="item in selected.summary.results"
          :key="item.id"
        >
          <div class="row">
            <b>{{ item.id }}</b
            ><code>{{ item.grader }}</code
            ><span class="pill" :class="item.passed ? 'green' : 'red'">{{
              item.error ? "错误" : item.passed ? "通过" : "失败"
            }}</span>
            <span class="muted" v-if="item.baselinePassed != null"
              >基线
              {{
                item.baselineError || (item.baselinePassed ? "通过" : "失败")
              }}</span
            >
          </div>
          <pre>{{ item.error || item.output || "（空输出）" }}</pre>
        </article>
      </section>
    </template>
  </div>
</template>
