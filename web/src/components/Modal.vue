<script setup lang="ts">
import { ref, onMounted } from "vue";
defineProps<{
  title: string;
  busy?: boolean;
  error?: string;
  confirm?: string;
  disabled?: boolean;
  danger?: boolean;
}>();
defineEmits<{ close: []; submit: [] }>();
const dialog = ref<HTMLDialogElement>();
onMounted(() => dialog.value?.showModal());
</script>
<template>
  <dialog
    ref="dialog"
    :aria-label="title"
    @cancel.prevent="!busy && $emit('close')"
  >
    <form class="stack" @submit.prevent="!busy && !disabled && $emit('submit')">
      <div class="row">
        <h2>{{ title }}</h2>
        <button
          class="ghost end"
          type="button"
          aria-label="关闭"
          :disabled="busy"
          @click="$emit('close')"
        >
          ×
        </button>
      </div>
      <fieldset :disabled="busy" class="stack"><slot /></fieldset>
      <div v-if="error" class="alert" role="alert">{{ error }}</div>
      <footer class="row">
        <button
          class="end"
          type="button"
          :disabled="busy"
          @click="$emit('close')"
        >
          取消</button
        ><button
          :disabled="busy || disabled"
          :class="danger ? 'danger' : 'primary'"
        >
          {{ busy ? "处理中…" : confirm || "确认" }}
        </button>
      </footer>
    </form>
  </dialog>
</template>
