<script setup lang="ts">
import { computed, ref } from "vue";
import type { Asset } from "../types/prompt";
import { slugifySnippetAlias } from "../utils/prompt";

const props = defineProps<{
  snippets: Asset[];
  activeCounts: Record<string, number>;
  hasProjectScope: boolean;
  includeArchived: boolean;
  loading: boolean;
}>();

const emit = defineEmits<{
  create: [];
  openDetail: [asset: Asset];
  toggleArchived: [val: boolean];
  refresh: [];
}>();

const scopeFilter = ref<"all" | "project" | "tenant">("all");

const filtered = computed(() =>
  props.snippets.filter((s) => {
    const isTenant = !s.projectID;
    if (scopeFilter.value === "project" && isTenant) return false;
    if (scopeFilter.value === "tenant" && !isTenant) return false;
    return true;
  }),
);
</script>

<template>
  <div class="topbar">
    <div class="row" style="gap: 12px">
      <span style="font-size: 16px; font-weight: 650">公共片段</span>
      <div class="seg">
        <button
          type="button"
          class="seg-btn"
          :class="{ active: scopeFilter === 'all' }"
          @click="scopeFilter = 'all'"
        >
          全部
        </button>
        <button
          v-if="hasProjectScope"
          type="button"
          class="seg-btn"
          :class="{ active: scopeFilter === 'project' }"
          @click="scopeFilter = 'project'"
        >
          项目共享
        </button>
        <button
          type="button"
          class="seg-btn"
          :class="{ active: scopeFilter === 'tenant' }"
          @click="scopeFilter = 'tenant'"
        >
          公司共享
        </button>
      </div>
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
        + 新建片段
      </button>
    </div>
  </div>

  <div class="page-scroll">
    <div
      v-if="!filtered.length"
      class="card empty-card"
      style="margin: 32px auto"
    >
      <div class="fw6">暂无公共片段</div>
      <div class="small muted">
        把安全红线、输出规范、品牌语气沉淀为公共片段，供项目或全租户 Prompt
        复用。
      </div>
      <button type="button" class="btn btn-sm btn-dark" @click="emit('create')">
        + 新建片段
      </button>
    </div>

    <div v-else class="card" style="overflow: hidden">
      <table>
        <thead>
          <tr>
            <th>片段名称</th>
            <th>共享范围</th>
            <th>版本数 / 最新</th>
            <th>线上活跃引用</th>
            <th>状态</th>
            <th style="text-align: right">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="s in filtered"
            :key="s.id"
            class="row-click"
            @click="emit('openDetail', s)"
          >
            <td>
              <div class="fw6">{{ s.name }}</div>
              <div class="xs muted mono" style="margin-top: 2px">
                &#123;&#123;&gt; {{ slugifySnippetAlias(s.name) }}&#125;&#125;
              </div>
            </td>
            <td>
              <span
                class="pill"
                :class="s.projectID ? 'pill-gray' : 'pill-violet'"
              >
                {{ s.projectID ? "项目共享" : "公司共享" }}
              </span>
            </td>
            <td class="mono small">
              <template v-if="s.latestVersion">
                共 {{ s.latestVersion }} 版 · <b>v{{ s.latestVersion }}</b>
              </template>
              <span v-else class="xs muted">尚无版本</span>
            </td>
            <td>
              <span
                v-if="(activeCounts[s.id] ?? 0) > 0"
                class="pill pill-green"
              >
                {{ activeCounts[s.id] }} 处线上引用
              </span>
              <span v-else class="xs muted">暂无</span>
            </td>
            <td>
              <span
                class="pill"
                :class="s.archivedAt ? 'pill-gray' : 'pill-green'"
              >
                {{ s.archivedAt ? "已归档" : "可用" }}
              </span>
            </td>
            <td style="text-align: right" @click.stop>
              <div class="row" style="justify-content: flex-end; gap: 4px">
                <button
                  type="button"
                  class="btn btn-xs"
                  @click="emit('openDetail', s)"
                >
                  版本历史
                </button>
                <button
                  v-if="!s.archivedAt"
                  type="button"
                  class="btn btn-xs btn-dark"
                  @click="emit('openDetail', s)"
                >
                  编辑新版
                </button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>
