<script setup lang="ts">
import FormField from '../../components/FormField.vue'
import SettingHelp from '../../components/SettingHelp.vue'
import { routeText as t } from '../../i18n/messages/routes.ts'
import { reasoningEfforts } from '../../reasoning.ts'
import type { ReasoningEffort } from '../../types.ts'
import type { InheritedField, RouteForm } from './routeForm.ts'

type FieldNote = { source: string; badge?: string }
const props = defineProps<{ form: RouteForm; legend: string; creating?: boolean; notes: Partial<Record<InheritedField, FieldNote>> }>()
const emit = defineEmits<{ edit: [field: InheritedField]; restore: [] }>()

const capabilities = [
  ['text_conversation', 'conversation', 'conversationHelp'],
  ['streaming', 'stream', 'streamHelp'],
  ['tools', 'tools', 'toolsHelp'],
  ['reasoning', 'reasoning', 'reasoningHelp'],
  ['input_image', 'image', 'imageHelp'],
  ['input_audio', 'audio', 'audioInputHelp'],
  ['output_image', 'imageGeneration', 'imageGenerationHelp'],
] as const
const limits = [
  ['context_window_tokens', 'windowTokens', 'windowHelp'],
  ['max_output_tokens', 'outputTokens', 'outputLimitHelp'],
] as const

function withSource(help: string, field: InheritedField) {
  const source = props.notes[field]?.source
  return source ? help + '\n' + t('source', { source }) : help
}

function editEffort(effort: ReasoningEffort) {
  const { form } = props
  form.reasoning_efforts_known = true
  form.reasoning_effort_map[effort] ??= effort
  emit('edit', 'reasoning_efforts')
  emit('edit', 'reasoning_effort_map')
}
</script>

<template>
  <fieldset class="form-stack">
    <legend>{{ legend }} <SettingHelp :label="legend" :text="creating ? t('discoveryHelp') : t('overridesHint')" /></legend>
    <div class="restore-row">
      <span>{{ creating ? t('restoreNew') : t('restoreEdit') }}</span>
      <button class="button button--small button--secondary" type="button" @click="emit('restore')">{{ t('restore') }}</button>
    </div>
    <div class="form-grid form-grid--four">
      <FormField v-for="[field, label, help] in capabilities" :key="field" :label="t(label)" :help="withSource(t(help), field)" :note="notes[field]?.badge" v-slot="control">
        <select v-bind="control" v-model="form[field]" @change="emit('edit', field)">
          <option value="supported">{{ t('supported') }}</option>
          <option value="unsupported">{{ t('unsupported') }}</option>
          <option value="unknown">{{ t('unknown') }}</option>
        </select>
      </FormField>
    </div>
  </fieldset>
  <fieldset class="form-stack">
    <legend>{{ t('capacity') }}</legend>
    <div class="form-grid">
      <FormField v-for="[field, label, help] in limits" :key="field" :label="t(label)" :help="withSource(t(help), field)" :note="notes[field]?.badge" v-slot="control">
        <input v-bind="control" v-model="form[field]" type="number" min="1" step="1" :placeholder="t('optionalUnknown')" @input="emit('edit', field)">
      </FormField>
    </div>
  </fieldset>
  <fieldset class="form-stack">
    <legend>{{ t('mapping') }} <SettingHelp :label="t('mapping')" :text="t('mappingHelp')" /></legend>
    <FormField toggle :label="t('setLevels')" :help="withSource(t('levelsHint'), 'reasoning_efforts')" v-slot="control">
      <input v-bind="control" v-model="form.reasoning_efforts_known" type="checkbox" @change="emit('edit', 'reasoning_efforts')">
    </FormField>
    <div class="effort-options">
      <label v-for="effort in reasoningEfforts" :key="effort" class="toggle-row">
        <input v-model="form.supported_reasoning_efforts" type="checkbox" :value="effort" @change="editEffort(effort)">
        {{ effort }}
      </label>
    </div>
    <p v-if="!form.reasoning_efforts_known" class="field-help" role="status">{{ t('unknownEfforts') }}</p>
    <p v-else-if="!form.supported_reasoning_efforts.length" class="inline-warning" role="status">{{ t('emptyLevels') }}</p>
    <div v-if="form.supported_reasoning_efforts.length" class="form-grid">
      <FormField v-for="effort in form.supported_reasoning_efforts" :key="effort" :label="t('upstream', { effort })"
        :help="withSource(t('mapLevelHelp', { effort }), 'reasoning_effort_map')" v-slot="control">
        <select v-bind="control" v-model="form.reasoning_effort_map[effort]" @change="emit('edit', 'reasoning_effort_map')">
          <option v-for="target in reasoningEfforts" :key="target" :value="target">{{ target }}</option>
        </select>
      </FormField>
    </div>
    <div v-if="notes.reasoning_efforts?.badge || notes.reasoning_effort_map?.badge" class="field-help effort-sources">
      <span v-if="notes.reasoning_efforts?.badge">{{ t('levelSource', { note: notes.reasoning_efforts.badge }) }}</span>
      <span v-if="notes.reasoning_effort_map?.badge">{{ t('mapSource', { note: notes.reasoning_effort_map.badge }) }}</span>
    </div>
  </fieldset>
</template>

<style scoped>
.restore-row { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; color: var(--ink-soft); font-size: .8rem; }
.restore-row span { flex: 1 1 260px; }
.effort-sources { display: flex; flex-wrap: wrap; gap: 4px 18px; }
.effort-options { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 8px; }
.effort-options .toggle-row { align-items: center; gap: 6px; padding: 8px; }
.effort-options input { flex: none; margin: 0; }
@media (max-width: 620px) {
  .effort-options { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
</style>
