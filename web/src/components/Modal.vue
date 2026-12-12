<script setup lang="ts">
defineProps<{
  open: boolean;
  title: string;
  large?: boolean;
}>();
const emit = defineEmits<{ close: [] }>();
</script>

<template>
  <div v-if="open" class="overlay" @click.self="emit('close')">
    <div
      class="modal"
      :class="{ 'modal-lg': large }"
      role="dialog"
      aria-modal="true"
      :aria-label="title"
    >
      <div class="modal-head">
        <div class="modal-title">{{ title }}</div>
        <button
          type="button"
          class="btn btn-ghost btn-sm"
          aria-label="关闭弹窗"
          @click="emit('close')"
        >
          ✕
        </button>
      </div>
      <div class="modal-body">
        <slot />
      </div>
      <div v-if="$slots.footer" class="modal-foot">
        <slot name="footer" />
      </div>
    </div>
  </div>
</template>
