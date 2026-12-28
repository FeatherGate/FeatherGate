<script setup lang="ts">
defineProps<{ label: string; value: string; options: Array<[string, string]>; active?: boolean }>()
const emit = defineEmits<{ change: [value: string] }>()
</script>

<template>
  <label class="gw-usage-select" :class="{ 'is-active': active }">
    <span>{{ label }}</span>
    <select :value="value" :aria-label="label" @change="emit('change', ($event.target as HTMLSelectElement).value)">
      <option v-for="[key, text] in options" :key="key" :value="key">{{ text }}</option>
    </select>
  </label>
</template>
