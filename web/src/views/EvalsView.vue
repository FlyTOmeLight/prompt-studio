<script setup lang="ts">
import { computed, reactive, ref, watch } from "vue";
import { allPages, describe, type Client } from "../api/client";
import type {
  Asset,
  EvalRun,
  GoldenEvalCase,
  VersionSummary,
} from "../types/prompt";
import { formatShortTime } from "../utils/prompt";

const props = defineProps<{
  api: Client;
  prompts: Asset[];
  initialPromptId: string;
  initialVersion?: number;
}>();

const emit = defineEmits<{
  openDetail: [id: string];
  toast: [message: string];
}>();

const tab = ref<"dataset" | "replay" | "improver">("dataset");
const selectedPromptId = ref("");
const versions = ref<VersionSummary[]>([]);
const runs = ref<EvalRun[]>([]);
const activeDetail = ref<EvalRun | null>(null);
const loading = ref(false);
const running = ref(false);
const error = ref("");

const form = reactive({
  versionNumber: 0,
  baselineVersion: "",
  model: "",
  passThreshold: 0.8,
  inputMode: "cases" as "cases" | "dataset",
  casesJson: "",
  datasetURI: "",
});

const publishedPrompts = computed(() =>
  props.prompts.filter((p) => p.latestVersion > 0),
);

const selectedPrompt = computed(
  () => props.prompts.find((p) => p.id === selectedPromptId.value) ?? null,
);

async function loadPromptVersions(id: string) {
  if (!id) {
    versions.value = [];
    runs.value = [];
    return;
  }
  loading.value = true;
  error.value = "";
  try {
    const a = props.api.asset(id);
    const vList = await allPages((cursor) => a.versions(cursor));
    versions.value = vList;
    if (
      props.initialVersion &&
      vList.some((v) => v.number === props.initialVersion)
    ) {
      form.versionNumber = props.initialVersion;
    } else if (!vList.some((v) => v.number === form.versionNumber)) {
      form.versionNumber = vList[0]?.number ?? 0;
    }
    if (form.versionNumber) {
      await loadVersionRuns();
    } else {
      runs.value = [];
    }
  } catch (e) {
    error.value = describe(e);
  } finally {
    loading.value = false;
  }
}

async function loadVersionRuns() {
  if (!selectedPromptId.value || !form.versionNumber) {
    runs.value = [];
    return;
  }
  try {
    runs.value = await allPages((cursor) =>
      props.api
        .asset(selectedPromptId.value)
        .listVersionEvals(form.versionNumber, cursor),
    );
  } catch (e) {
    error.value = describe(e);
  }
}

function fillExampleCases() {
  const sample: GoldenEvalCase[] = [
    {
      id: "case-1",
      variables: { name: "Ada" },
      grader: "contains",
      expected: "Ada",
    },
  ];
  form.inputMode = "cases";
  form.casesJson = JSON.stringify(sample, null, 2);
}

async function runEval() {
  if (!selectedPromptId.value || !form.versionNumber) {
    error.value = "请先选择已发布版本的 Prompt";
    return;
  }
  running.value = true;
  error.value = "";
  try {
    const base = {
      model: form.model.trim() || undefined,
      passThreshold: Number(form.passThreshold),
      baselineVersion: form.baselineVersion
        ? Number(form.baselineVersion)
        : undefined,
    };
    let payload;
    if (form.inputMode === "dataset") {
      if (!form.datasetURI.trim()) {
        throw new Error("请填写 Dataset URI");
      }
      payload = { ...base, datasetURI: form.datasetURI.trim() };
    } else {
      let cases: unknown;
      try {
        cases = JSON.parse(form.casesJson);
      } catch {
        throw new Error("测试用例 JSON 格式无效");
      }
      if (!Array.isArray(cases) || !cases.length) {
        throw new Error("请提供至少一条测试用例");
      }
      payload = { ...base, cases: cases as GoldenEvalCase[] };
    }

    const res = await props.api
      .asset(selectedPromptId.value)
      .runGoldenEval(form.versionNumber, payload);
    activeDetail.value = res;
    await loadVersionRuns();
    emit(
      "toast",
      `评测完成：${res.status}（通过率 ${(res.summary.passRate * 100).toFixed(0)}%）`,
    );
  } catch (e) {
    error.value = describe(e);
  } finally {
    running.value = false;
  }
}

async function openDetail(evalID: string) {
  if (!selectedPromptId.value) return;
  error.value = "";
  try {
    activeDetail.value = await props.api
      .asset(selectedPromptId.value)
      .getEvalRun(evalID);
  } catch (e) {
    error.value = describe(e);
  }
}

watch(
  () => [props.initialPromptId, props.prompts.length] as const,
  () => {
    if (
      props.initialPromptId &&
      props.prompts.some((p) => p.id === props.initialPromptId)
    ) {
      selectedPromptId.value = props.initialPromptId;
    } else if (
      !selectedPromptId.value ||
      !props.prompts.some((p) => p.id === selectedPromptId.value)
    ) {
      selectedPromptId.value =
        publishedPrompts.value[0]?.id ?? props.prompts[0]?.id ?? "";
    }
  },
  { immediate: true },
);

watch(
  selectedPromptId,
  (id) => {
    activeDetail.value = null;
    loadPromptVersions(id);
  },
  { immediate: true },
);

watch(
  () => form.versionNumber,
  () => {
    activeDetail.value = null;
    loadVersionRuns();
  },
);
</script>

<template>
  <!-- Prototype Exact Topbar -->
  <div class="topbar">
    <div class="row" style="gap: 12px">
      <h2 style="margin: 0; font-size: 16px; font-weight: 650">评测与回放</h2>
      <div class="seg">
        <button
          type="button"
          class="seg-btn"
          :class="{ active: tab === 'dataset' }"
          @click="tab = 'dataset'"
        >
          测试集评测 (Golden Set)
        </button>
        <button
          type="button"
          class="seg-btn"
          :class="{ active: tab === 'replay' }"
          @click="tab = 'replay'"
        >
          会话回放 (Session Replay)
        </button>
        <button
          type="button"
          class="seg-btn"
          :class="{ active: tab === 'improver' }"
          @click="tab = 'improver'"
        >
          Prompt 优化器 (Improver)
        </button>
      </div>
    </div>

    <div class="row">
      <span class="pill pill-gray">M2 已上线 · M3 规划</span>
    </div>
  </div>

  <div class="page-scroll col" style="gap: 16px">
    <!-- M3 Roadmap Placeholders -->
    <div
      v-if="tab === 'replay' || tab === 'improver'"
      class="card empty-card"
      style="margin: 36px auto; max-width: 520px"
    >
      <span class="pill pill-violet">M3 规划中</span>
      <div class="fw6" style="font-size: 15px">
        {{
          tab === "replay"
            ? "会话回放（Session Replay）"
            : "Prompt 优化器（Prompt Improver）"
        }}
      </div>
      <div class="small muted">
        {{
          tab === "replay"
            ? "从真实线上 Agent 会话分叉回放、开启只读保护对比新旧 Prompt 轨迹与花费，计划于 M3 交付。"
            : "基于失败轨迹自动迭代提示词并输出待审草稿，计划于 M3 交付。"
        }}
      </div>
      <button
        type="button"
        class="btn btn-sm btn-dark"
        @click="tab = 'dataset'"
      >
        返回测试集评测 (Golden Set)
      </button>
    </div>

    <!-- Real Golden Set (Prototype Header + Crisp Cards) -->
    <template v-else>
      <div class="between" style="flex-wrap: wrap">
        <div>
          <div class="fw6" style="font-size: 15px">
            测试集批量对比：{{ selectedPrompt?.name ?? "未选择 Prompt" }}
          </div>
          <div class="xs muted">
            通过评测的 Run ID 可直接用于开启了「生产需通过评测」门禁的版本上线
          </div>
        </div>
        <div class="row">
          <button
            v-if="selectedPrompt"
            type="button"
            class="btn btn-sm"
            @click="emit('openDetail', selectedPrompt.id)"
          >
            版本详情
          </button>
          <button type="button" class="btn btn-sm" @click="fillExampleCases">
            填入示例
          </button>
          <button
            type="button"
            class="btn btn-sm btn-blue"
            :disabled="running || !form.versionNumber"
            @click="runEval"
          >
            {{ running ? "评测中..." : "运行评测" }}
          </button>
        </div>
      </div>

      <div v-if="error" class="alert alert-red" role="alert">{{ error }}</div>

      <div class="card" style="padding: 14px 16px">
        <div class="grid-3" style="margin-bottom: 10px">
          <div class="col">
            <label class="xs fw6 muted" for="ev-prompt">Prompt</label>
            <select id="ev-prompt" v-model="selectedPromptId" class="select">
              <option v-for="p in prompts" :key="p.id" :value="p.id">
                {{ p.name }} ({{
                  p.latestVersion ? `v${p.latestVersion}` : "未发布"
                }})
              </option>
            </select>
          </div>
          <div class="col">
            <label class="xs fw6 muted" for="ev-ver">评测版本</label>
            <select
              id="ev-ver"
              v-model.number="form.versionNumber"
              aria-label="评测版本"
              class="select"
            >
              <option v-for="v in versions" :key="v.number" :value="v.number">
                v{{ v.number }}
                {{ v.commitMessage ? `· ${v.commitMessage}` : "" }}
              </option>
            </select>
          </div>
          <div class="col">
            <label class="xs fw6 muted" for="ev-base"
              >基线版本（可选对比）</label
            >
            <select
              id="ev-base"
              v-model="form.baselineVersion"
              aria-label="基线版本"
              class="select"
            >
              <option value="">不对比基线</option>
              <option
                v-for="v in versions"
                :key="v.number"
                :value="String(v.number)"
              >
                v{{ v.number }}
              </option>
            </select>
          </div>
        </div>

        <div class="grid-3" style="margin-bottom: 10px">
          <div class="col">
            <label class="xs fw6 muted" for="ev-model">模型（可选）</label>
            <input
              id="ev-model"
              v-model="form.model"
              class="input mono"
              placeholder="留空使用服务端默认"
            />
          </div>
          <div class="col">
            <label class="xs fw6 muted" for="ev-thresh"
              >通过阈值（0 - 1）</label
            >
            <input
              id="ev-thresh"
              v-model.number="form.passThreshold"
              type="number"
              step="0.05"
              min="0"
              max="1"
              class="input mono"
            />
          </div>
          <div class="col">
            <label class="xs fw6 muted" for="ev-mode">用例来源</label>
            <select id="ev-mode" v-model="form.inputMode" class="select">
              <option value="cases">内联用例 JSON (cases)</option>
              <option value="dataset">Artifact 数据集 (datasetURI)</option>
            </select>
          </div>
        </div>

        <div v-if="form.inputMode === 'cases'" class="col">
          <label class="xs fw6 muted" for="ev-cases">测试用例 JSON</label>
          <textarea
            id="ev-cases"
            v-model="form.casesJson"
            class="textarea mono"
            style="min-height: 96px"
            placeholder='[{"id":"case-1","variables":{"name":"Ada"},"grader":"contains","expected":"Ada"}]'
          />
        </div>
        <div v-else class="col">
          <label class="xs fw6 muted" for="ev-dataset">Dataset URI</label>
          <input
            id="ev-dataset"
            v-model="form.datasetURI"
            class="input mono"
            placeholder="artifact://..."
          />
        </div>
      </div>

      <!-- History Table -->
      <div class="card" style="overflow: hidden">
        <div
          class="between"
          style="padding: 12px 16px; border-bottom: 1px solid var(--border)"
        >
          <span class="small fw6">
            历史评测记录（v{{ form.versionNumber || "—" }} · {{ runs.length }}）
          </span>
          <button
            type="button"
            class="btn btn-xs"
            :disabled="loading"
            @click="loadVersionRuns"
          >
            刷新
          </button>
        </div>
        <table v-if="runs.length">
          <thead>
            <tr>
              <th>Run ID</th>
              <th>状态</th>
              <th>通过率</th>
              <th>基线变化</th>
              <th>模型</th>
              <th>创建时间</th>
              <th style="text-align: right">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in runs" :key="r.id">
              <td class="mono xs">{{ r.id }}</td>
              <td>
                <span
                  class="pill"
                  :class="
                    r.status === 'passed'
                      ? 'pill-green'
                      : r.status === 'running'
                        ? 'pill-blue'
                        : 'pill-red'
                  "
                >
                  {{ r.status }}
                </span>
              </td>
              <td class="small">
                {{ (r.summary.passRate * 100).toFixed(0) }}%（{{
                  r.summary.passedCount
                }}
                pass / {{ r.summary.failedCount }} fail /
                {{ r.summary.errorCount }} err）
              </td>
              <td class="xs muted">
                {{
                  r.summary.passRateDelta !== undefined
                    ? `${r.summary.passRateDelta >= 0 ? "+" : ""}${(r.summary.passRateDelta * 100).toFixed(1)}%`
                    : "—"
                }}
              </td>
              <td class="mono xs">{{ r.summary.model || "—" }}</td>
              <td class="xs muted">{{ formatShortTime(r.createdAt) }}</td>
              <td style="text-align: right">
                <button
                  type="button"
                  class="btn btn-xs"
                  @click="openDetail(r.id)"
                >
                  查看明细
                </button>
              </td>
            </tr>
          </tbody>
        </table>
        <div v-else class="small muted" style="padding: 14px 16px">
          该版本暂无评测记录。点击右上角「填入示例」并「运行评测」。
        </div>
      </div>

      <!-- Detail Card -->
      <div
        v-if="activeDetail"
        aria-label="评测明细"
        class="card"
        style="overflow: hidden"
      >
        <div
          class="between"
          style="padding: 12px 16px; border-bottom: 1px solid var(--border)"
        >
          <div class="row">
            <span class="small fw6">评测明细</span>
            <code class="xs">{{ activeDetail.id }}</code>
          </div>
          <span
            class="pill"
            :class="
              activeDetail.status === 'passed' ? 'pill-green' : 'pill-red'
            "
          >
            {{ activeDetail.status }} ·
            {{ (activeDetail.summary.passRate * 100).toFixed(0) }}%
          </span>
        </div>
        <table v-if="activeDetail.summary.results?.length">
          <thead>
            <tr>
              <th>用例 ID</th>
              <th>Grader</th>
              <th>结果</th>
              <th>基线</th>
              <th>输出 / 错误</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="item in activeDetail.summary.results" :key="item.id">
              <td class="mono xs">{{ item.id }}</td>
              <td class="mono xs">{{ item.grader }}</td>
              <td>
                <span
                  class="pill"
                  :class="item.passed ? 'pill-green' : 'pill-red'"
                >
                  {{ item.passed ? "passed" : "failed" }}
                </span>
              </td>
              <td class="xs muted">
                {{
                  item.baselinePassed !== undefined
                    ? item.baselinePassed
                      ? "passed"
                      : "failed"
                    : "—"
                }}
              </td>
              <td class="xs" style="white-space: pre-wrap">
                {{ item.error || item.output || "—" }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
  </div>
</template>
