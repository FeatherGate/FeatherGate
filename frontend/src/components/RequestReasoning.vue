<script setup lang="ts">
import { diagnosticsText as t } from '../i18n/messages/diagnostics.ts'
import { computed } from 'vue'
import { requestTrace } from '../reasoningTrace.ts'
import type { RequestAttempt, RequestReasoning } from '../types.ts'

const props = defineProps<{ reasoning?: RequestReasoning; attempts: RequestAttempt[] }>()
const trace = computed(() => requestTrace(props.reasoning, props.attempts))
</script>

<template>
  <section class="request-reasoning">
    <h3>{{ t('reasoning') }}</h3>
    <dl v-if="trace" class="detail-grid detail-grid--four">
      <div v-for="([label, value], index) in trace" :key="index"><dt>{{ label }}</dt><dd>{{ value }}</dd></div>
    </dl>
    <p v-else class="diagnostic-note">{{ t('historical') }}</p>
    <details v-if="reasoning?.received_parameters && Object.keys(reasoning.received_parameters).length">
      <summary>{{ t('clientParams') }}</summary>
      <div class="attempt-parameters"><code v-for="(value, path) in reasoning.received_parameters" :key="path">{{ path }} = {{ JSON.stringify(value) }}</code></div>
    </details>
    <p class="diagnostic-note">{{ t('reasoningNote') }}</p>
  </section>
</template>
