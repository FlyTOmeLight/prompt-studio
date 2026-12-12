<script setup lang="ts">
import { onMounted, ref } from "vue";
import type { Dependents } from "../types/prompt";
import { describe, type AssetApi } from "../api/client";
const { api } = defineProps<{ api: AssetApi }>();
const data = ref<Dependents>(),
  error = ref("");
const groups = { activeItems: "当前引用", historicalItems: "历史引用" };
onMounted(async () => {
  try {
    data.value = await api.dependents();
  } catch (e) {
    error.value = describe(e);
  }
});
</script>
<template>
  <div class="stack">
    <p role="alert" class="alert" v-if="error">{{ error }}</p>
    <section
      class="panel stack"
      v-for="(name, key) in groups"
      :key="key"
      :aria-label="name"
    >
      <h2>{{ name }} · {{ data?.[key]?.length || 0 }}</h2>
      <div
        class="group stack"
        v-for="d in data?.[key]"
        :key="d.promptAssetID + d.promptVersion + d.snippetAlias"
      >
        <div class="row">
          <b>{{ d.promptName }} v{{ d.promptVersion }}</b
          ><span class="muted">{{ d.projectID || "租户共享" }}</span>
          <span class="pill green" v-for="alias in d.aliases" :key="alias">{{
            alias
          }}</span>
        </div>
        <code>{{ d.snippetAlias }} → {{ d.snippetVersionURI }}</code>
      </div>
      <p v-if="!data?.[key]?.length" class="muted">
        {{ data ? "暂无可见引用" : "加载中…" }}
      </p>
    </section>
  </div>
</template>
