<script setup lang="ts">
import { ref, watch, onMounted, computed } from "vue";
import { allPages, describe, type AssetApi } from "../api/client";
import type {
  Action,
  Alias,
  Asset,
  Audit,
  Compatibility,
  Resolution,
  VersionSummary,
  Environment,
} from "../types/prompt";
import AgentRollout from "./AgentRollout.vue";
import Modal from "../components/Modal.vue";
const { api, asset } = defineProps<{ api: AssetApi; asset: Asset }>();
const aliases = ref<Alias[]>([]),
  audits = ref<Audit[]>([]),
  versions = ref<VersionSummary[]>([]),
  filter = ref<Environment | "">("");
const error = ref(""),
  busy = ref(false),
  modalError = ref("");
const chosen = ref<Alias>(),
  action = ref<Action>("promote"),
  target = ref<number>(),
  check = ref<Compatibility>();
const evalRunId = ref("");
const gated = computed(
  () =>
    chosen.value?.alias === "production" &&
    asset.prodRequireEval &&
    action.value === "promote",
);
const force = ref(false),
  reason = ref(""),
  unknown = ref<Audit>(),
  status = ref<Resolution["resolvedStatus"]>(),
  revision = ref<number | "">("");
const changes = computed(() =>
  audits.value.filter((a) => a.status === "unknown"),
);
function rollbackVersions(alias: Alias) {
  const released = new Set(
    audits.value
      .filter((a) => a.alias === alias.alias && a.status === "succeeded")
      .map((a) => a.toVersion),
  );
  return versions.value.filter(
    (v) => v.number !== alias.versionNumber && released.has(v.number),
  );
}
const options = computed(() =>
  action.value === "rollback" && chosen.value
    ? rollbackVersions(chosen.value)
    : versions.value,
);
const blocked = computed(
  () =>
    !check.value ||
    check.value.targetVersion !== target.value ||
    (!check.value.compatible &&
      chosen.value?.alias === "production" &&
      !force.value),
);
async function load() {
  busy.value = true;
  error.value = "";
  try {
    audits.value = await allPages((c) => api.audits(undefined, c));
    aliases.value = (await api.aliases()).items;
    versions.value = await allPages(api.versions);
  } catch (e) {
    error.value = describe(e);
  } finally {
    busy.value = false;
  }
}
onMounted(load);
function open(alias: Alias, act: Action) {
  action.value = act;
  chosen.value = alias;
  modalError.value = "";
  force.value = false;
  reason.value = "";
  target.value =
    options.value.find((v) => v.number !== alias.versionNumber)?.number ??
    options.value[0]?.number;
}
watch(
  [chosen, target],
  async ([a, v], _, cleanup) => {
    let live = true;
    cleanup(() => (live = false));
    check.value = undefined;
    evalRunId.value = "";
    modalError.value = "";
    force.value = false;
    if (!a || !v) return;
    try {
      const result = await api.compatibility(a.alias, v);
      if (live) check.value = result;
    } catch (e) {
      if (live) modalError.value = describe(e);
    }
  },
  { flush: "pre" },
);
function resolve(a: Audit) {
  unknown.value = a;
  status.value = undefined;
  reason.value = "";
  revision.value = "";
  modalError.value = "";
}
async function submit() {
  busy.value = true;
  try {
    if (chosen.value && check.value && !blocked.value) {
      await api.release(chosen.value.alias, action.value, {
        targetVersion: check.value.targetVersion,
        evalRunId: (gated.value && evalRunId.value) || undefined,
        force: force.value,
        reason: reason.value,
      });
    } else if (unknown.value && status.value) {
      await api.resolveAudit(unknown.value.id, {
        resolvedStatus: status.value,
        reason: reason.value,
        toAliasRevision: revision.value === "" ? undefined : revision.value,
      });
    }
    chosen.value = undefined;
    unknown.value = undefined;
    await load();
  } catch (e) {
    chosen.value = undefined;
    unknown.value = undefined;
    await load();
    error.value = [describe(e), error.value].filter(Boolean).join(" · ");
  } finally {
    busy.value = false;
  }
}
</script>
<template>
  <div class="stack">
    <div role="alert" class="alert" v-if="error">{{ error }}</div>
    <div v-for="a in changes" :key="a.id" class="alert row" role="alert">
      {{ a.alias }} → v{{ a.toVersion }} 发布结果未知，请核对实际版本后处理。
      <button class="end" :disabled="busy" @click="resolve(a)">
        处理未知结果
      </button>
    </div>
    <div class="environments">
      <section
        v-for="a in aliases"
        :key="a.alias"
        class="panel stack"
        :aria-label="a.alias"
      >
        <div class="row">
          <h2>{{ a.alias }}</h2>
          <span
            v-if="a.alias === 'production' && asset.prodRequireEval"
            class="pill amber"
            >需通过评测</span
          >
          <span class="pill end" :class="{ green: a.versionNumber }">{{
            a.versionNumber ? "v" + a.versionNumber : "未设置"
          }}</span>
        </div>
        <p class="muted">
          r{{ a.revision }}
          {{
            a.updatedAt ? " · " + new Date(a.updatedAt).toLocaleString() : ""
          }}
        </p>
        <div class="row" v-if="!asset.archivedAt">
          <button
            class="primary"
            :disabled="busy || !versions.length"
            @click="open(a, 'promote')"
          >
            提升版本
          </button>
          <button
            :disabled="busy || !a.versionNumber || !rollbackVersions(a).length"
            @click="open(a, 'rollback')"
          >
            回滚
          </button>
        </div>
      </section>
    </div>
    <AgentRollout
      v-if="asset.promptType === 'text' && !asset.archivedAt"
      :api="api"
      :asset="asset"
      :versions="versions"
      :busy="busy"
      @refresh="load"
    />
    <section class="panel stack">
      <div class="row">
        <h2>发布审计</h2>
        <select class="end" v-model="filter" aria-label="筛选环境">
          <option value="">全部环境</option>
          <option v-for="a in aliases" :key="a.alias">{{ a.alias }}</option>
        </select>
        <button :disabled="busy" @click="load">刷新</button>
      </div>
      <div class="scroll">
        <table>
          <thead>
            <tr>
              <th>时间</th>
              <th>环境</th>
              <th>操作</th>
              <th>版本</th>
              <th>状态</th>
              <th>操作者</th>
              <th>评测 ID</th>
              <th>原因</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="a in audits.filter((a) => !filter || a.alias === filter)"
              :key="a.id"
            >
              <td>{{ new Date(a.createdAt).toLocaleString() }}</td>
              <td v-if="a.targetAgentID">
                <div class="row">
                  <span class="pill">Agent {{ a.targetAgentID }}</span
                  ><span class="pill amber">{{ a.canaryWeight }}%</span>
                </div>
                <small
                  >{{ a.subAgentName }} r{{ a.fromAliasRevision }} →
                  {{
                    a.toAliasRevision != null ? "r" + a.toAliasRevision : "—"
                  }}</small
                >
              </td>
              <td v-else>{{ a.alias }}</td>
              <td>
                {{ a.action }}{{ a.force ? " · 强制" : ""
                }}{{ a.forceMigrateActiveSessions ? " · 迁移会话" : "" }}
              </td>
              <td>
                {{ a.fromVersion ? "v" + a.fromVersion : "—" }} → v{{
                  a.toVersion
                }}
              </td>
              <td>
                <span
                  class="pill"
                  :class="
                    a.status === 'succeeded'
                      ? 'green'
                      : a.status === 'pending'
                        ? 'amber'
                        : 'red'
                  "
                  >{{ a.status }}</span
                >
              </td>
              <td>{{ a.actorID }}</td>
              <td>
                <code>{{ a.evalRunId || "—" }}</code>
              </td>
              <td>{{ a.reason }} {{ a.resolutionReason }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <p
        class="muted"
        v-if="!audits.some((a) => !filter || filter === a.alias)"
      >
        {{ busy ? "加载中…" : "暂无发布记录" }}
      </p>
    </section>
    <Modal
      v-if="chosen"
      :title="
        (action === 'promote' ? '提升版本' : '回滚') + ' · ' + chosen.alias
      "
      :error="modalError"
      :busy="busy"
      :disabled="blocked"
      @submit="submit"
      @close="chosen = undefined"
    >
      <label
        >目标版本<select v-model="target">
          <option v-for="v in options" :key="v.number" :value="v.number">
            v{{ v.number }} {{ v.commitMessage }}
          </option>
        </select></label
      >
      <template v-if="check">
        <div :class="check.compatible ? 'success' : 'alert'">
          {{ check.currentVersion ? "v" + check.currentVersion : "未设置" }} →
          v{{ check.targetVersion }} ·
          {{ check.compatible ? "兼容" : "存在破坏性变更" }}
        </div>
        <p
          class="alert"
          v-for="i in check.breakingChanges"
          :key="i.code + i.field"
        >
          {{ i.field }} · {{ i.code }} · {{ i.message }}
        </p>
        <p class="notice" v-for="i in check.warnings" :key="i.code + i.field">
          {{ i.field }} · {{ i.code }} · {{ i.message }}
        </p>
        <label v-if="gated"
          >评测 ID（可选）<input
            v-model.trim="evalRunId"
            placeholder="默认使用目标版本最近通过的评测"
        /></label>
        <p class="notice" v-if="gated">
          请先在「评测」中验证目标版本。强制切换需要管理权限和操作原因。
        </p>
        <label class="check" v-if="!check.compatible || gated"
          ><input
            type="checkbox"
            v-model="force"
          />强制切换（需管理权限）</label
        ></template
      >
      <p v-else-if="!modalError">正在检查兼容性…</p>
      <p
        class="muted"
        v-if="chosen.alias === 'production' && asset.prodRequireAdmin"
      >
        生产环境需要管理权限。
      </p>
      <label
        >操作原因{{ action === "rollback" || force ? " *" : ""
        }}<textarea
          :required="action === 'rollback' || force"
          maxlength="512"
          rows="3"
          v-model.trim="reason"
        />
      </label>
    </Modal>
    <Modal
      v-if="unknown"
      title="处理未知结果"
      :busy="busy"
      :disabled="!status || !reason"
      @close="unknown = undefined"
      @submit="submit"
    >
      <p>{{ unknown.alias }} → v{{ unknown.toVersion }} · {{ unknown.id }}</p>
      <p class="notice">请先核实上游实际切换结果。此操作仅更新审计记录。</p>
      <label
        >核实结果<select required v-model="status">
          <option :value="undefined" disabled>请选择</option>
          <option>succeeded</option>
          <option>failed</option>
        </select></label
      >
      <label
        >{{
          unknown.targetAgentID ? "Agent 灰度修订号" : "目标别名修订号"
        }}（可选）<input type="number" min="0" v-model.number="revision"
      /></label>
      <label
        >处理依据<textarea
          v-model.trim="reason"
          required
          maxlength="512"
        /></label
    ></Modal>
  </div>
</template>
