<script setup lang="ts">
import type { PageKey } from '../types'

defineProps<{ name: PageKey }>()

const icons: Record<PageKey, string[]> = {
  dashboard: ['M4 4h6v7H4z', 'M14 4h6v4h-6z', 'M14 12h6v8h-6z', 'M4 15h6v5H4z'],
  providers: ['M4 5h16v5H4z', 'M4 14h16v5H4z', 'M8 7.5h.01', 'M8 16.5h.01'],
  routes: ['M6 4v10', 'M6 20a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5z', 'M18 9a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5z', 'M18 9c0 5-4 6.5-12 8'],
  groups: ['M12 3 3 7.5l9 4.5 9-4.5L12 3z', 'M3 12l9 4.5 9-4.5', 'M3 16.5 12 21l9-4.5'],
  keys: ['M14.5 9.5a4.5 4.5 0 1 1-9 0 4.5 4.5 0 0 1 9 0z', 'M13.2 12.7 20 19.5', 'M17.5 17l2-2'],
  probe: ['M3 12h4l2.5-6 5 12 2.5-6h4'],
  playground: ['M5 7l5 5-5 5', 'M12 17h7'],
  requests: ['M9 6h11', 'M9 12h11', 'M9 18h11', 'M4.5 6h.01', 'M4.5 12h.01', 'M4.5 18h.01'],
  usage: ['M4 20h16', 'M7 16v-4', 'M12 16V7', 'M17 16v-7'],
  settings: ['M5 20v-6', 'M5 10V4', 'M12 20v-8', 'M12 8V4', 'M19 20v-4', 'M19 12V4', 'M3 14h4', 'M10 8h4', 'M17 16h4'],
}
</script>

<template>
  <svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    <path v-for="d in icons[name]" :key="d" :d="d" />
  </svg>
</template>
