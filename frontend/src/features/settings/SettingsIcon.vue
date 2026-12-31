<script setup lang="ts">
const paths = {
  gateway: 'M4 7h7M15 7h5M4 17h3M11 17h9M15 7a2 2 0 1 1-4 0 2 2 0 0 1 4 0ZM11 17a2 2 0 1 1-4 0 2 2 0 0 1 4 0Z',
  retention: 'M5 3h14v18H5zM9 8h6M9 12h6M9 16h3',
  account: 'M16 8a4 4 0 1 1-8 0 4 4 0 0 1 8 0ZM4.5 21a7.5 6.5 0 0 1 15 0',
  config: 'M3 8h17m-5-5 5 5-5 5M21 16H4m5-5-5 5 5 5',
  status: 'M2 12h5l3-8 4 16 3-8h5',
  display: 'M3 4h18v13H3zM12 17v4m-4 0h8',
  columns: 'M3 5h18v14H3zM9 5v14m6-14v14',
  clock: 'M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0ZM12 7v5l3 2',
  memory: 'M5 5h14v14H5zM9 9h6v6H9zM9 5V2m6 3V2M9 22v-3m6 3v-3M5 9H2m3 6H2m20-6h-3m3 6h-3',
  network: 'M12 3 4 6v5c0 5 4 8 8 10 4-2 8-5 8-10V6zM9 12l2 2 4-5',
  export: 'M12 3v12m-5-5 5 5 5-5M4 16v4h16v-4',
  import: 'M12 15V3m-5 5 5-5 5 5M4 16v4h16v-4',
}
defineProps<{ name: keyof typeof paths }>()
</script>

<template>
  <svg aria-hidden="true" viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
    <path :d="paths[name]" />
  </svg>
</template>
