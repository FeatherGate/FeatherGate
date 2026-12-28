<script setup lang="ts">
import { playgroundText as t } from '../../i18n/messages/playground.ts'
// The settings that belong to one API.
import type { Prompt } from './request.ts'

const props = defineProps<{ prompt: Prompt }>()

const selects = [
  ['summary', ['auto', 'concise', 'detailed']],
  ['verbosity', ['low', 'medium', 'high']],
] as const

function insertExample() {
  // Once inserted the example belongs to the draft, even after a language change.
  props.prompt.questions_json = JSON.stringify([
    { type: 'choice', name: 'category', instructions: t('category'), choices: [t('physics'), t('chemistry'), t('other')].map(value => ({ value })) },
    { type: 'predicate', name: 'has_formula', instructions: t('formula') },
  ], null, 2)
}
</script>

<template>
  <div v-if="prompt.api === 'transcriptions'" class="form-stack">
    <div class="field-grid">
      <label>{{ t('language') }}<input v-model="prompt.language" type="text" :placeholder="t('languageHint')" spellcheck="false"></label>
      <label>{{ t('responseFormat') }}<select v-model="prompt.response_format" :aria-label="t('responseFormat')"><option value="json">{{ t('jsonDefault') }}</option><option value="text">text</option></select></label>
    </div>
    <small class="muted">{{ t('multipart') }}</small>
  </div>
  <div v-else-if="prompt.api === 'decisions'" class="form-stack">
    <div class="gw-playground-label-row"><label for="gw-playground-questions">{{ t('questionsJSON') }}</label><button type="button" class="button button--small button--secondary" :disabled="Boolean(prompt.questions_json.trim())" @click="insertExample">{{ t('insertExample') }}</button></div>
    <textarea id="gw-playground-questions" v-model="prompt.questions_json" class="mono" rows="8" spellcheck="false" placeholder='[{"type": "choice", "name": "…", "instructions": "…", "choices": [{"value": "…"}]}]' />
    <small class="muted">{{ t('questionsHint') }}</small>
  </div>
  <div v-else class="form-stack">
    <small class="muted">{{ t('parametersHint') }}</small>
    <div v-if="prompt.api === 'responses'" class="form-stack">
      <div class="field-grid">
        <label v-for="[field, values] in selects" :key="field">{{ t(field) }}<select v-model="prompt[field]" :aria-label="t(field)"><option value="default">{{ t('defaultOption') }}</option><option v-for="value in values" :key="value" :value="value">{{ value }}</option></select></label>
      </div>
      <label class="toggle-row toggle-row--compact"><input v-model="prompt.store" type="checkbox"><span>{{ t('store') }}</span></label>
      <label>{{ t('previous') }}<input v-model="prompt.previous_response_id" type="text" placeholder="resp_…" spellcheck="false"></label>
    </div>
    <label v-else-if="prompt.stream" class="toggle-row toggle-row--compact"><input v-model="prompt.include_usage" type="checkbox"><span>{{ t('usage') }}</span></label>
  </div>
</template>
