<script setup lang="ts">
import { computed } from 'vue'
import { columnPickerText as t } from '../../i18n/messages/columnPicker.ts'
import { fields, type FieldGroup } from './columns.ts'
import { columnSaveFailed, columnSelection, resetColumns, setColumn } from './columnPreferences.ts'

const groups: FieldGroup[] = ['basic', 'performance', 'usage', 'diagnostics']
const sections = groups.map(group => ({ group, choices: fields.filter(field => field.group === group) }))
const lastColumn = computed(() => fields.filter(({ id }) => columnSelection.value[id]).length === 1)
</script>

<template>
  <div class="column-picker" data-column-picker>
    <div class="column-groups">
      <fieldset v-for="{ group, choices } in sections" :key="group">
        <legend>{{ t(group) }}</legend>
        <label v-for="field in choices" :key="field.id">
          <input type="checkbox" :data-column-id="field.id" :checked="columnSelection[field.id]"
            :disabled="lastColumn && columnSelection[field.id]"
            @change="setColumn(field.id, ($event.target as HTMLInputElement).checked)" />
          {{ field.label() }}
        </label>
      </fieldset>
    </div>
    <div class="picker-footer">
      <div class="field-help" role="status">
        <span v-if="columnSaveFailed" class="save-warning" data-column-storage-warning>{{ t('saveFailed') }}</span>
        <span v-else>{{ t('scope') }}</span>
        <span v-if="lastColumn"> {{ t('minimum') }}</span>
      </div>
      <button class="text-button" type="button" data-column-reset @click="resetColumns">{{ t('reset') }}</button>
    </div>
  </div>
</template>

<style scoped>
.column-picker {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  overflow-wrap: anywhere;
  container-type: inline-size;
}
.column-groups {
  min-height: 80px;
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 14px 12px;
  overflow: auto;
  overscroll-behavior: contain;
  scroll-padding-block: 8px;
}
@container (min-width: 680px) {
  .column-groups { grid-template-columns: repeat(4, minmax(0, 1fr)); }
}
fieldset { padding: 0; border: 0; }
legend { padding: 0 4px 4px; }
label {
  display: flex;
  align-items: center;
  min-height: 30px;
  padding: 4px;
  border-radius: 6px;
  font-size: 13px;
  font-weight: 400;
  cursor: pointer;
}
label:hover { background: var(--gw-hover); }
label:has(:disabled) { cursor: default; }
input[type=checkbox] {
  flex: none;
  width: 16px;
  height: 16px;
  min-height: 0;
  padding: 0;
  margin: 0;
  accent-color: var(--accent-dark);
  cursor: inherit;
}
input:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.save-warning { color: var(--amber); font-weight: 600; }
.picker-footer {
  display: flex;
  flex: none;
  align-items: center;
  gap: 12px;
  margin-top: 12px;
  padding-top: 10px;
  border-top: 1px solid var(--line);
}
.picker-footer button { flex: none; min-height: 28px; margin-left: auto; }
@media (max-height: 450px) {
  .picker-footer { margin-top: 4px; padding-top: 4px; }
}
@media (pointer: coarse) {
  label, .picker-footer button { min-height: 38px; }
}
</style>
