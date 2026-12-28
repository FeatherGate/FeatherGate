<script setup lang="ts">
import type { Change } from './metrics.ts'

defineProps<{ change: Change; title?: string }>()
</script>

<template>
  <span class="gw-usage-delta" :class="{ 'is-up': change.direction === 'up', 'is-down': change.direction === 'down' }" :title="title">{{ change.text }}</span>
</template>
