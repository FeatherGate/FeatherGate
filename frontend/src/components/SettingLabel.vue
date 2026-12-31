<script setup lang="ts">
import SettingHelp from './SettingHelp.vue'

defineProps<{ field: string; label: string; help?: string }>()
</script>

<template>
  <div class="setting-label">
    <label :for="field">{{ label }}</label>
    <SettingHelp v-if="help" :label="label" :text="help" :description-id="field + '-help'" />
  </div>
</template>
