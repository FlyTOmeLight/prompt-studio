<script setup lang="ts">
import { reactive, watch } from "vue";
import type { Scope } from "../api/client";
import Modal from "./Modal.vue";

const props = defineProps<{
  open: boolean;
  scope: Scope;
}>();

const emit = defineEmits<{
  close: [];
  apply: [scope: Scope];
  disconnect: [];
}>();

const form = reactive({
  token: "",
  tenant: "",
  mode: "project" as "project" | "tenant",
  project: "",
});
const error = reactive({ message: "" });

watch(
  () => [props.open, props.scope] as const,
  ([open, s]) => {
    if (!open) return;
    form.token = s.token;
    form.tenant = s.tenant;
    form.mode = s.project ? "project" : "tenant";
    form.project = s.project;
    error.message = "";
  },
  { immediate: true },
);

function submit() {
  const token = form.token.trim();
  const tenant = form.tenant.trim();
  const project = form.mode === "project" ? form.project.trim() : "";
  if (!token) {
    error.message = "请填写 Bearer Token";
    return;
  }
  if (!tenant) {
    error.message = "请填写 Tenant ID";
    return;
  }
  if (form.mode === "project" && !project) {
    error.message = "项目级作用域必须填写 Project ID";
    return;
  }
  error.message = "";
  emit("apply", { token, tenant, project });
}
</script>

<template>
  <Modal :open="open" title="连接与工作区作用域" @close="emit('close')">
    <div v-if="error.message" class="alert alert-red" role="alert">
      {{ error.message }}
    </div>

    <div class="col">
      <label class="small fw6" for="scope-token">Bearer Token</label>
      <input
        id="scope-token"
        v-model="form.token"
        type="password"
        class="input mono"
        placeholder="输入 Forge 用户或服务 Bearer Token"
        autocomplete="off"
      />
    </div>

    <div class="col">
      <label class="small fw6" for="scope-tenant">Tenant ID</label>
      <input
        id="scope-tenant"
        v-model="form.tenant"
        class="input mono"
        placeholder="例如 t_767d0159113adcf8bffedcb9"
      />
    </div>

    <div class="col">
      <label class="small fw6" for="scope-mode">作用域</label>
      <select id="scope-mode" v-model="form.mode" class="select">
        <option value="project">项目</option>
        <option value="tenant">租户共享</option>
      </select>
    </div>

    <div v-if="form.mode === 'project'" class="col">
      <label class="small fw6" for="scope-project">Project ID</label>
      <input
        id="scope-project"
        v-model="form.project"
        class="input mono"
        placeholder="例如 p_6a54419083fafae1df96c90f"
      />
      <div class="xs muted">
        项目级模式下可管理本项目
        Prompt、项目共享片段，并自动引用同租户共享片段。
      </div>
    </div>
    <div v-else class="xs muted">
      租户共享模式下管理全租户共享的 Prompt 与公共片段（不传
      <code>x-forge-project-id</code>）。
    </div>

    <template #footer>
      <button
        type="button"
        class="btn btn-ghost btn-sm"
        @click="emit('disconnect')"
      >
        清除凭据
      </button>
      <div class="row">
        <button type="button" class="btn" @click="emit('close')">取消</button>
        <button type="button" class="btn btn-dark" @click="submit">
          应用范围
        </button>
      </div>
    </template>
  </Modal>
</template>
