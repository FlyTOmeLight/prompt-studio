<script setup lang="ts">
import { computed, ref, watch } from "vue";
import { describe, type AssetApi } from "../api/client";
import { json } from "./editor";
import type {
  Asset,
  AgentAction,
  AgentRolloutResponse,
  VersionSummary,
} from "../types/prompt";
const { api, asset, versions, busy } = defineProps<{
  api: AssetApi;
  asset: Asset;
  versions: VersionSummary[];
  busy: boolean;
}>();
const emit = defineEmits<{ refresh: [] }>();
const agentID = ref(""),
  action = ref<AgentAction>("agent_canary_start"),
  target = ref<number>(),
  revision = ref(0),
  weight = ref(10),
  subAgent = ref(""),
  promptDefaults = ref("");
const force = ref(false),
  migrate = ref(false),
  reason = ref(""),
  evalRunId = ref("");
const loading = ref(false),
  error = ref(""),
  result = ref<AgentRolloutResponse>();
const start = computed(() => action.value === "agent_canary_start");
const promote = computed(() => action.value === "agent_canary_promote");
const rollback = computed(() => action.value === "agent_canary_rollback");
const weighted = computed(
  () => start.value || action.value === "agent_canary_adjust",
);
watch([agentID, action], () => {
  force.value = migrate.value = false;
  error.value = reason.value = evalRunId.value = "";
});
watch([agentID, action, target, subAgent], () => {
  promptDefaults.value = "";
});
watch(agentID, () => {
  result.value = undefined;
  revision.value = 0;
  subAgent.value = "";
});
async function submit() {
  if (loading.value || busy) return;
  loading.value = true;
  result.value = undefined;
  error.value = "";
  try {
    const out = await api.agentRollout({
      agentID: agentID.value,
      action: action.value,
      expectedRolloutRevision: revision.value,
      targetVersion: start.value ? target.value : undefined,
      subAgentName: (start.value && subAgent.value) || undefined,
      promptDefaults:
        start.value && promptDefaults.value.trim()
          ? json(promptDefaults.value, "Prompt 默认值")
          : undefined,
      canaryWeight: weighted.value ? weight.value : 0,
      forceMigrateActiveSessions: rollback.value && migrate.value,
      reason: reason.value,
      force: promote.value && force.value,
      evalRunId: (promote.value && evalRunId.value) || undefined,
    });
    result.value = out;
    promptDefaults.value = "";
    if (out.agent) revision.value = out.agent.rolloutRevision;
    force.value = migrate.value = false;
    reason.value = evalRunId.value = "";
  } catch (e) {
    error.value = describe(e);
  } finally {
    loading.value = false;
    emit("refresh");
  }
}
</script>
<template>
  <section class="panel stack" aria-label="Agent 灰度发布">
    <div class="row">
      <h2>Agent 灰度发布</h2>
      <span class="pill">会话粘性</span
      ><span class="muted end">仅 Agent 所有者可操作</span>
    </div>
    <form @submit.prevent="submit">
      <fieldset class="stack" :disabled="busy || loading">
        <div class="row">
          <label
            >Agent ID<input required maxlength="128" v-model.trim="agentID"
          /></label>
          <label
            >灰度操作<select v-model="action" aria-label="灰度操作">
              <option value="agent_canary_start">启动灰度</option>
              <option value="agent_canary_adjust">调整权重</option>
              <option value="agent_canary_promote">晋升为主版本</option>
              <option value="agent_canary_rollback">回滚灰度</option>
            </select></label
          >
          <label
            >预期灰度修订号<input
              type="number"
              required
              min="0"
              v-model.number="revision"
          /></label>
        </div>
        <div class="row" v-if="weighted">
          <template v-if="start">
            <label
              >目标 Prompt 版本<select
                required
                aria-label="目标 Prompt 版本"
                v-model="target"
              >
                <option disabled :value="undefined">选择已发布版本</option>
                <option v-for="v in versions" :key="v.number" :value="v.number">
                  v{{ v.number }} {{ v.commitMessage }}
                </option>
              </select></label
            >
            <label
              >子 Agent 名称<input
                placeholder="留空则更新主 Agent"
                v-model.trim="subAgent"
            /></label>
          </template>
          <label
            >灰度权重（%）<input
              required
              type="number"
              min="1"
              max="100"
              v-model.number="weight"
          /></label>
        </div>
        <label v-if="start"
          >Prompt 默认值（可选）<input
            v-model="promptDefaults"
            autocomplete="off"
            spellcheck="false"
            placeholder="留空继承兼容的默认值，输入 {} 清空，输入 JSON 对象替换"
        /></label>
        <div class="row" v-if="promote && asset.prodRequireEval">
          <label
            >评测 ID（可选）<input
              v-model.trim="evalRunId"
              placeholder="默认使用候选版本最近通过的评测"
          /></label>
          <label class="check"
            ><input
              type="checkbox"
              v-model="force"
            />强制晋升（需管理权限）</label
          >
        </div>
        <template v-if="rollback">
          <p class="notice">
            灰度权重将归零。新会话使用主版本，已有会话默认保持原版本。
          </p>
          <label class="check"
            ><input
              type="checkbox"
              v-model="migrate"
            />强制迁移符合条件的存量灰度会话</label
          >
        </template>
        <div class="row">
          <input
            aria-label="灰度原因"
            v-model.trim="reason"
            :required="rollback || force"
            maxlength="512"
            :placeholder="
              rollback || force ? '填写操作原因（必填）' : '操作原因（可选）'
            "
          />
          <button
            :class="rollback ? 'danger' : 'primary'"
            :disabled="
              !agentID || (start && !target) || ((rollback || force) && !reason)
            "
          >
            {{ loading ? "提交中…" : "提交灰度操作" }}
          </button>
        </div>
      </fieldset>
    </form>
    <div v-if="error" role="alert" class="alert">{{ error }}</div>
    <div role="status" v-if="result" class="success row">
      <template v-if="result.agent">
        <strong
          >{{ result.agent.id }} · r{{ result.agent.rolloutRevision }}</strong
        >
        <span>主版本 v{{ result.agent.publishedVersion }}</span>
        <span>{{
          result.agent.canaryVersion
            ? "候选 v" + result.agent.canaryVersion
            : "无候选版本"
        }}</span>
        <span>灰度 {{ result.agent.canaryWeight }}%</span>
      </template>
      <strong v-else>已人工确认灰度操作成功</strong>
      <span class="end"
        >已迁移 {{ result.migratedSessions ?? "未知" }} 个会话</span
      >
    </div>
  </section>
</template>
