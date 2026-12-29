<script setup lang="ts">
import FormField from '../../components/FormField.vue'
import SettingHelp from '../../components/SettingHelp.vue'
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
  <div v-if="prompt.api === 'transcriptions'" class="form-grid">
    <FormField :label="t('language')" :help="t('languageHelp')" v-slot="control">
      <input v-bind="control" v-model="prompt.language" type="text" :placeholder="t('languageHint')" spellcheck="false">
    </FormField>
    <FormField :label="t('responseFormat')" :help="t('formatHelp')" v-slot="control">
      <select v-bind="control" v-model="prompt.response_format">
        <option value="json">{{ t('jsonDefault') }}</option>
        <option value="text">text</option>
      </select>
    </FormField>
  </div>
  <div v-else-if="prompt.api === 'decisions'" class="form-field">
    <div class="gw-playground-label-row">
      <div class="field-heading">
        <label for="gw-playground-questions">{{ t('questionsJSON') }}</label>
        <SettingHelp :label="t('questionsJSON')" :text="t('questionsHint')" description-id="gw-playground-questions-help" />
      </div>
      <button type="button" class="button button--small button--secondary" :disabled="Boolean(prompt.questions_json.trim())" @click="insertExample">{{ t('insertExample') }}</button>
    </div>
    <textarea id="gw-playground-questions" v-model="prompt.questions_json" aria-describedby="gw-playground-questions-help"
      class="mono" rows="8" spellcheck="false" placeholder='[{"type": "choice", "name": "…", "instructions": "…", "choices": [{"value": "…"}]}]' />
  </div>
  <template v-else-if="prompt.api === 'responses'">
    <div class="form-grid">
      <FormField v-for="[field, values] in selects" :key="field" :label="t(field)" :help="t(field === 'summary' ? 'summaryHelp' : 'verbosityHelp')" v-slot="control">
        <select v-bind="control" v-model="prompt[field]">
          <option value="default">{{ t('defaultOption') }}</option>
          <option v-for="value in values" :key="value" :value="value">{{ value }}</option>
        </select>
      </FormField>
    </div>
    <FormField :label="t('previous')" :help="t('previousHelp')" v-slot="control">
      <input v-bind="control" v-model="prompt.previous_response_id" type="text" placeholder="resp_…" spellcheck="false">
    </FormField>
    <FormField toggle :label="t('store')" :help="t('storeHelp')" v-slot="control">
      <input v-bind="control" v-model="prompt.store" type="checkbox">
    </FormField>
    <p v-if="prompt.store" class="inline-warning" role="status">{{ t('storeWarning') }}</p>
  </template>
  <FormField v-else-if="prompt.stream" toggle :label="t('usage')" :help="t('usageHelp')" v-slot="control">
    <input v-bind="control" v-model="prompt.include_usage" type="checkbox">
  </FormField>
</template>

<style scoped>
.gw-playground-label-row { flex-wrap: wrap; }
</style>
