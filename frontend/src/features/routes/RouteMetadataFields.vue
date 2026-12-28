<script setup lang="ts">
// Capabilities, limits and reasoning efforts. Each comes from the upstream until it is edited here.
import { routeText as t } from '../../i18n/messages/routes.ts'
import { computed } from 'vue'
import { reasoningEfforts } from '../../reasoning.ts'
import type { ReasoningEffort } from '../../types.ts'
import type { CapabilityField, InheritedField, RouteForm } from './routeForm.ts'

type Note = CapabilityField | 'text_conversation' | 'context_window_tokens' | 'max_output_tokens' | 'reasoning_efforts_unknown'
const props = defineProps<{ form: RouteForm; legend: string; notes: Partial<Record<Note, string>> }>()
const emit = defineEmits<{ edit: [field: InheritedField] }>()

const capabilities = computed<Array<[CapabilityField | 'text_conversation', string]>>(() => [
  ['text_conversation', t('conversation')], ['streaming', 'streaming'], ['tools', 'tools'], ['reasoning', 'reasoning'],
  ['input_image', t('image')], ['input_audio', t('audio')], ['output_image', t('imageGeneration')],
])
const limits = computed<Array<['context_window_tokens' | 'max_output_tokens', string]>>(() => [
  ['context_window_tokens', t('windowTokens')], ['max_output_tokens', t('outputTokens')],
])

function editEffort(effort: ReasoningEffort) {
  const { form } = props
  form.reasoning_efforts_known = true
  form.reasoning_effort_map[effort] ??= effort
  emit('edit', 'reasoning_efforts')
  emit('edit', 'reasoning_effort_map')
}
</script>

<template>
  <fieldset>
    <legend>{{ legend }}</legend>
    <slot name="capabilities" />
    <div class="form-grid form-grid--four">
      <label v-for="[field, label] in capabilities" :key="field">{{ label }}<select v-model="form[field]" @change="emit('edit', field)"><option value="supported">{{ t('supported') }}</option><option value="unsupported">{{ t('unsupported') }}</option><option value="unknown">{{ t('unknown') }}</option></select><small v-if="notes[field]">{{ notes[field] }}</small></label>
    </div>
  </fieldset>
  <fieldset>
    <legend>{{ t('capacity') }}</legend>
    <div class="form-grid">
      <label v-for="[field, label] in limits" :key="field">{{ label }}<input v-model="form[field]" type="number" min="1" step="1" :placeholder="t('optionalUnknown')" @input="emit('edit', field)"><small>{{ notes[field] }}</small></label>
    </div>
  </fieldset>
  <fieldset>
    <legend>{{ t('mapping') }}</legend>
    <slot name="efforts" />
    <label class="toggle-row"><input v-model="form.reasoning_efforts_known" type="checkbox" @change="emit('edit', 'reasoning_efforts')"><span><strong>{{ t('setLevels') }}</strong><small>{{ t('levelsHint') }}</small></span></label>
    <div class="form-grid form-grid--four">
      <label v-for="effort in reasoningEfforts" :key="effort" class="toggle-row"><input v-model="form.supported_reasoning_efforts" type="checkbox" :value="effort" @change="editEffort(effort)"><span><strong>{{ effort }}</strong></span></label>
    </div>
    <div v-if="form.supported_reasoning_efforts.length" class="form-stack">
      <div v-for="effort in form.supported_reasoning_efforts" :key="effort" class="form-grid">
        <label>{{ t('client') }} <code>{{ effort }}</code><input :value="effort" disabled></label>
        <label>{{ t('upstream') }}<select v-model="form.reasoning_effort_map[effort]" @change="emit('edit', 'reasoning_effort_map')"><option v-for="target in reasoningEfforts" :key="target" :value="target">{{ target }}</option></select></label>
      </div>
    </div>
    <p v-if="!form.reasoning_efforts_known" class="inline-warning">{{ notes.reasoning_efforts_unknown }}</p>
  </fieldset>
</template>
