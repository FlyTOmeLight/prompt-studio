<script setup lang="ts">
import { computed, ref } from "vue";
import type { Alias, Asset } from "../types/prompt";
import { formatShortTime } from "../utils/prompt";

const props = defineProps<{
  prompts: Asset[];
  aliasesMap: Record<string, Alias[]>;
  includeArchived: boolean;
  loading: boolean;
}>();

const emit = defineEmits<{
  create: [];
  openPlayground: [id: string];
  openDetail: [id: string];
  toggleArchived: [val: boolean];
  refresh: [];
}>();

const query = ref("");

const filtered = computed(() => {
  const q = query.value.trim().toLowerCase();
  return props.prompts.filter((p) => {
    if (!q) return true;
    return (
      p.name.toLowerCase().includes(q) ||
      (p.description ?? "").toLowerCase().includes(q)
    );
  });
});

function envBadges(id: string) {
  const items = props.aliasesMap[id] ?? [];
  const order = ["production", "staging", "preview"] as const;
  return order
    .map((env) => items.find((a) => a.alias === env))
    .filter((a): a is Alias => Boolean(a && a.versionNumber !== null));
}
</script>

<template>
  <!-- Prototype Clean Prompts Topbar -->
  <div class="topbar">
    <div class="row" style="gap: 12px">
      <span style="font-size: 16px; font-weight: 650">Prompts</span>
      <input
        v-model="query"
        class="input"
        aria-label="搜索 Prompt"
        style="height: 30px; width: 240px"
        placeholder="搜索名称或描述..."
      />
    </div>

    <div class="row" style="gap: 12px">
      <label class="row xs muted" style="cursor: pointer">
        <input
          type="checkbox"
          :checked="includeArchived"
          @change="
            emit('toggleArchived', ($event.target as HTMLInputElement).checked)
          "
        />
        <span>包含已归档</span>
      </label>
      <button type="button" class="btn btn-sm btn-dark" @click="emit('create')">
        + 新建 Prompt
      </button>
    </div>
  </div>

  <div class="page-scroll">
    <div
      v-if="!filtered.length"
      class="card empty-card"
      style="margin: 32px auto"
    >
      <div class="fw6">暂无符合条件的 Prompt</div>
      <div class="small muted">
        新建一个 Prompt 开始编写模板、测试变量并发布版本。
      </div>
      <button type="button" class="btn btn-sm btn-dark" @click="emit('create')">
        + 新建 Prompt
      </button>
    </div>

    <div v-else class="card" style="overflow: hidden">
      <table>
        <thead>
          <tr>
            <th>名称</th>
            <th>类型</th>
            <th>发布环境（生产 / 预发 / 预览）</th>
            <th>最新版本</th>
            <th>更新时间</th>
            <th style="text-align: right">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="p in filtered"
            :key="p.id"
            class="row-click"
            @click="emit('openDetail', p.id)"
          >
            <td>
              <div class="row" style="gap: 6px">
                <span class="fw6">{{ p.name }}</span>
                <span v-if="p.archivedAt" class="pill pill-gray">已归档</span>
              </div>
              <div class="xs muted" style="margin-top: 2px">
                {{ p.description || "—" }}
              </div>
            </td>
            <td>
              <span
                class="pill"
                :class="p.promptType === 'chat' ? 'pill-blue' : 'pill-gray'"
              >
                {{ p.promptType === "chat" ? "Chat · 对话" : "Text · Agent" }}
              </span>
            </td>
            <td>
              <div class="row" style="flex-wrap: wrap; gap: 6px">
                <span
                  v-for="a in envBadges(p.id)"
                  :key="a.alias"
                  class="pill"
                  :class="
                    a.alias === 'production'
                      ? 'pill-green'
                      : a.alias === 'staging'
                        ? 'pill-blue'
                        : 'pill-cyan'
                  "
                >
                  <span
                    v-if="a.alias === 'production'"
                    class="dot"
                    style="background: var(--green)"
                  />
                  {{
                    a.alias === "production"
                      ? "生产"
                      : a.alias === "staging"
                        ? "预发"
                        : "预览"
                  }}
                  v{{ a.versionNumber }}
                </span>
                <span v-if="!envBadges(p.id).length" class="xs muted">
                  未上线
                </span>
              </div>
            </td>
            <td class="mono small">
              {{ p.latestVersion ? `v${p.latestVersion}` : "—" }}
            </td>
            <td class="small muted">{{ formatShortTime(p.updatedAt) }}</td>
            <td style="text-align: right" @click.stop>
              <div class="row" style="justify-content: flex-end; gap: 4px">
                <button
                  type="button"
                  class="btn btn-xs"
                  @click="emit('openPlayground', p.id)"
                >
                  Playground
                </button>
                <button
                  type="button"
                  class="btn btn-xs"
                  @click="emit('openDetail', p.id)"
                >
                  管理版本
                </button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>
