<script setup lang="ts">
import { ref, computed, onMounted, watch } from "vue";
import { allPages, describe, type AssetApi } from "../api/client";
import type { Version, VersionSummary } from "../types/prompt";
import { pretty } from "./editor";
import { createTwoFilesPatch } from "diff";
import { html } from "diff2html";
import "diff2html/bundles/css/diff2html.min.css";
const { api } = defineProps<{ api: AssetApi }>();
const versions = ref<VersionSummary[]>([]),
  selected = ref<number>(),
  base = ref<number>(),
  current = ref<Version>(),
  previous = ref<Version>(),
  error = ref("");
const mode = ref<"side-by-side" | "line-by-line">("side-by-side");
onMounted(async () => {
  try {
    versions.value = await allPages(api.versions);
    selected.value = versions.value[0]?.number;
    base.value = versions.value[1]?.number;
  } catch (e) {
    error.value = describe(e);
  }
});
watch([selected, base], async ([number, from], _, cleanup) => {
  let valid = true;
  cleanup(() => (valid = false));
  error.value = "";
  current.value = undefined;
  previous.value = undefined;
  if (!number) return;
  try {
    const [v, b] = await Promise.all([
      api.version(number),
      from ? api.version(from) : undefined,
    ]);
    if (valid) {
      current.value = v;
      previous.value = b;
    }
  } catch (e) {
    if (valid) error.value = describe(e);
  }
});
function diffText(v: Version) {
  const { contentDigest, commitMessage, ...data } =
    v.promptPayload ?? v.snippetPayload;
  return pretty(data) + "\n";
}
const diff = computed(() => {
  if (!previous.value || !current.value) return "";
  const a = diffText(previous.value),
    b = diffText(current.value);
  if (a === b) return "";
  const patch = createTwoFilesPatch(
    "v" + base.value,
    "v" + selected.value,
    a,
    b,
  );
  return html(patch, {
    drawFileList: false,
    outputFormat: mode.value,
    matching: "none",
    maxLineLengthHighlight: 2000,
  });
});
</script>
<template>
  <div class="stack">
    <div v-if="error" class="alert" role="alert">{{ error }}</div>
    <div v-if="!versions.length" class="panel empty">尚无已发布版本</div>
    <template v-else>
      <div class="timeline">
        <button
          v-for="v in versions"
          :key="v.versionID"
          :aria-pressed="v.number === selected"
          @click="selected = v.number"
        >
          <b>v{{ v.number }}　{{ v.commitMessage }}</b
          ><small
            >{{ v.createdBy }} ·
            {{ new Date(v.publishedAt).toLocaleString() }}</small
          >
        </button>
      </div>
      <section class="panel stack" v-if="current">
        <h2>编译内容 · v{{ current.number }}</h2>
        <pre>{{
          current.snippetPayload?.content ??
          (current.promptPayload?.compiledMessages
            ? pretty(current.promptPayload.compiledMessages)
            : current.promptPayload?.compiledTemplate)
        }}</pre>
        <small>contentDigest</small
        ><code>{{
          (current.promptPayload ?? current.snippetPayload).contentDigest
        }}</code>
        <code>{{ current.versionURI }}</code>
      </section>
      <section class="panel stack" v-if="versions.length > 1">
        <div class="row">
          <h2>版本对比</h2>
          <select aria-label="基准版本" v-model="base">
            <option v-for="v in versions" :key="v.number" :value="v.number">
              v{{ v.number }}
            </option></select
          >→
          <select aria-label="目标版本" v-model="selected">
            <option v-for="v in versions" :key="v.number" :value="v.number">
              v{{ v.number }}
            </option>
          </select>
          <div class="segment end">
            <button
              :aria-pressed="mode === 'side-by-side'"
              @click="mode = 'side-by-side'"
            >
              并排</button
            ><button
              :aria-pressed="mode === 'line-by-line'"
              @click="mode = 'line-by-line'"
            >
              统一
            </button>
          </div>
        </div>
        <div v-if="diff" class="diff" v-html="diff"></div>
        <p v-else-if="previous">两个版本内容相同。</p>
      </section></template
    >
  </div>
</template>
