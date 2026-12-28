<script setup lang="ts">
withDefaults(defineProps<{ tone?: 'info' | 'warning' | 'danger' | 'success'; title?: string }>(), {
  tone: 'info',
})
</script>

<template>
  <div class="notice" :class="`notice--${tone}`" role="status">
    <strong v-if="title">{{ title }}</strong>
    <span><slot /></span>
  </div>
</template>
