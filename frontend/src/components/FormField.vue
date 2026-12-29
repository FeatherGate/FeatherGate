<script setup lang="ts">
import { computed, useId } from 'vue'
import SettingHelp from './SettingHelp.vue'

// Keep the native control, its model binding and its validation in the owning form.
// Only the title labels the input. The help button is a separate focus target.
const props = defineProps<{ label: string; help?: string; note?: string; toggle?: boolean }>()
const id = useId()
const description = computed(() => [
  props.help && id + '-help',
  props.note && id + '-note',
].filter(Boolean).join(' ') || undefined)
</script>

<template>
  <div class="form-field" :class="{ 'form-field--toggle': toggle }">
    <div class="field-heading">
      <label :for="id">{{ label }}</label>
      <SettingHelp v-if="help" :label="label" :text="help" :description-id="id + '-help'" />
    </div>
    <slot v-bind="{ id, 'aria-describedby': description }" />
    <span v-if="note" :id="id + '-note'" class="field-note">{{ note }}</span>
  </div>
</template>
