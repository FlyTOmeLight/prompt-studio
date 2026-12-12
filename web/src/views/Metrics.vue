<script setup lang="ts">
import { onMounted, ref } from "vue";
import { describe, type AssetApi } from "../api/client";
import type { PromptMetricsResponse } from "../types/prompt";
const { api } = defineProps<{ api: AssetApi }>();
const agentID = ref(""),
  busy = ref(false),
  error = ref(""),
  metrics = ref<PromptMetricsResponse>();
async function load() {
  if (busy.value) return;
  busy.value = true;
  error.value = "";
  metrics.value = undefined;
  try {
    metrics.value = await api.metrics({ agentID: agentID.value });
  } catch (e) {
    error.value = describe(e);
  } finally {
    busy.value = false;
  }
}
onMounted(load);
</script>
<template>
  <section class="panel stack">
    <form class="row" @submit.prevent="load">
      <h2>Agent 运行指标</h2>
      <span class="pill">最近 7 天</span>
      <input
        v-model.trim="agentID"
        :disabled="busy"
        aria-label="筛选 Agent ID"
        placeholder="全部 Agent · 输入 ID 筛选"
      />
      <button :disabled="busy">{{ busy ? "加载中…" : "刷新" }}</button>
    </form>
    <div role="alert" v-if="error" class="alert">{{ error }}</div>
    <template v-if="metrics">
      <p class="muted">
        {{ new Date(metrics.since).toLocaleString() }} 至
        {{ new Date(metrics.until).toLocaleString() }} ·
        成功率按已结束的运行计算
      </p>
      <div class="scroll" v-if="metrics.items.length">
        <table aria-label="运行指标对比">
          <thead>
            <tr>
              <th>Prompt</th>
              <th>Agent ID</th>
              <th>Agent 版本</th>
              <th>路由桶</th>
              <th>运行数</th>
              <th>成功率</th>
              <th>p50 (ms)</th>
              <th>p95 (ms)</th>
              <th>Tokens</th>
              <th>费用 (USD)</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="g in metrics.items"
              :key="
                JSON.stringify([
                  g.promptVersion,
                  g.agentID,
                  g.agentVersion,
                  g.routingBucket,
                ])
              "
            >
              <td>{{ g.promptVersion }}</td>
              <td>{{ g.agentID }}</td>
              <td>{{ g.agentVersion }}</td>
              <td>
                <span
                  class="pill"
                  :class="g.routingBucket === 'canary' ? 'amber' : 'green'"
                  >{{ g.routingBucket }}</span
                >
              </td>
              <td
                :title="`完成 ${g.completedCount} · 失败 ${g.failedCount} · 取消 ${g.canceledCount}`"
              >
                {{ g.runCount }}
              </td>
              <td>
                {{
                  g.completedCount + g.failedCount + g.canceledCount
                    ? (g.successRate * 100).toFixed(1) + "%"
                    : "—"
                }}
              </td>
              <td>{{ g.p50DurationMs.toFixed(1) }}</td>
              <td>{{ g.p95DurationMs.toFixed(1) }}</td>
              <td>{{ g.totalTokens }}</td>
              <td>{{ g.totalCostUSD.toFixed(6) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <p class="muted" v-else>当前范围内暂无运行记录</p>
    </template>
  </section>
</template>
<style scoped>
th,
td {
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
}
td:nth-child(n + 5),
th:nth-child(n + 5) {
  text-align: right;
}
</style>
