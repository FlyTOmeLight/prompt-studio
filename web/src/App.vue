<script setup lang="ts">
import { computed, ref, shallowRef, onBeforeUnmount } from "vue";
import type { Scope } from "./api/client";
import Directory from "./views/Directory.vue";
const key = "prompt-studio.scope";
const empty = { token: "", tenant: "", project: "" };
function readScope(): Scope {
  try {
    const data = JSON.parse(localStorage.getItem(key) || "{}");
    if (
      data?.tenant &&
      data.token &&
      [data.token, data.tenant, data.project].every(
        (v) => typeof v === "string",
      )
    )
      return data;
  } catch {}
  return { ...empty };
}
const connection = ref(0);
const active = shallowRef(readScope()),
  form = ref({ ...active.value }),
  project = ref(!!form.value.project),
  dirty = ref(false),
  storageWarning = ref(false);
const next = computed(() => ({
  ...form.value,
  project: project.value ? form.value.project : "",
}));
const changed = computed(
  () => JSON.stringify(active.value) !== JSON.stringify(next.value),
);
function apply(clear = false) {
  if (dirty.value && !confirm("切换范围会丢弃未保存的编辑，继续吗？")) return;
  if (clear) {
    form.value = { ...empty };
    project.value = false;
  }
  connection.value++;
  active.value = { ...next.value };
  dirty.value = false;
  try {
    if (clear) localStorage.removeItem(key);
    else localStorage.setItem(key, JSON.stringify(active.value));
    storageWarning.value = false;
  } catch {
    storageWarning.value = true;
  }
}
function beforeLeave(e: BeforeUnloadEvent) {
  if (dirty.value) e.preventDefault();
}
window.addEventListener("beforeunload", beforeLeave);
onBeforeUnmount(() => window.removeEventListener("beforeunload", beforeLeave));
</script>
<template>
  <header class="top">
    <div class="brand"><b class="logo">PS</b>Prompt Studio</div>
    <form class="row" @submit.prevent="apply()">
      <input
        type="password"
        aria-label="Bearer Token"
        required
        autocomplete="off"
        placeholder="Bearer Token"
        v-model.trim="form.token"
      />
      <input
        aria-label="Tenant ID"
        required
        placeholder="Tenant ID"
        v-model.trim="form.tenant"
      />
      <select aria-label="作用域" v-model="project">
        <option :value="false">租户共享</option>
        <option :value="true">项目</option>
      </select>
      <input
        v-if="project"
        aria-label="Project ID"
        required
        placeholder="Project ID"
        v-model.trim="form.project"
      />
      <button class="primary">{{ active.token ? "应用范围" : "连接" }}</button>
      <button type="button" v-if="active.token" @click="apply(true)">
        清除凭据
      </button>
    </form>
  </header>
  <div v-if="storageWarning" role="alert" class="alert">
    浏览器存储不可用，请检查本机保存的凭据。
  </div>
  <div v-if="active.token && changed" class="notice">
    更改尚未应用，当前仍在 {{ active.tenant }} /
    {{ active.project || "租户共享" }} 中操作。
  </div>
  <Directory
    v-if="active.token"
    :key="connection"
    :scope="active"
    v-model:dirty="dirty"
  />
  <main v-else class="welcome panel stack">
    <h1>连接工作区</h1>
    <p>
      在上方输入 Bearer Token 和租户
      ID。选择「租户共享」管理团队片段，或指定项目来编写和发布 Prompt。
    </p>
    <p class="muted">
      凭据和范围会保存在此浏览器的
      localStorage。请仅在可信设备使用，完成后可清除凭据。
    </p>
  </main>
</template>
