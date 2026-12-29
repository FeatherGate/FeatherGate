<script setup lang="ts">
import { useId } from 'vue'
import SettingHelp from '../../components/SettingHelp.vue'

const id = useId()
defineProps<{ label: string; help: string; value: string; options: Array<[string, string]>; active?: boolean }>()
const emit = defineEmits<{ change: [value: string] }>()
</script>

<template>
  <div class="gw-usage-select" :class="{ 'is-active': active }">
    <div class="field-heading">
      <label :for="id"><span>{{ label }}</span></label>
      <SettingHelp :label="label" :text="help" :description-id="id + '-help'" />
    </div>
    <select :id="id" :value="value" :aria-describedby="id + '-help'" @change="emit('change', ($event.target as HTMLSelectElement).value)">
      <option v-for="[key, text] in options" :key="key" :value="key">{{ text }}</option>
    </select>
  </div>
</template>

<style scoped>
.gw-usage-select { max-width: 100%; gap: 2px; }
.gw-usage-select .field-heading { gap: 0; }
.gw-usage-select select { min-width: 0; }
@media (max-width: 760px) {
  .gw-usage-select { flex-direction: column; align-items: stretch; gap: 5px; }
  .gw-usage-select select { width: 100%; }
}
</style>
