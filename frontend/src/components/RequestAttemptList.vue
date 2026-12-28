<script setup lang="ts">
import { diagnosticsText as t } from '../i18n/messages/diagnostics.ts'
import StatusPill from './StatusPill.vue'
import RequestDiagnostics from './RequestDiagnostics.vue'
import { attemptDeliveryMode, attemptOutcome, diagnosticReason, httpStatusLabel, reasoningDispatchLabel, reasoningEffortLabel, timingLabel } from '../diagnostics.ts'
import { formatDuration } from '../format.ts'
import { attemptTrace } from '../reasoningTrace.ts'
import type { RequestAttempt } from '../types.ts'

defineProps<{ attempts: RequestAttempt[] }>()
</script>

<template>
  <ol class="attempt-list diagnostic-attempt-list">
    <li v-for="attempt in attempts" :key="attempt.ordinal">
      <span class="attempt-ordinal">{{ attempt.ordinal }}</span>
      <div class="attempt-main">
        <div class="attempt-heading"><strong>{{ attempt.route }}</strong><StatusPill :value="attemptOutcome(attempt).tone" :label="attemptOutcome(attempt).label" /><small v-if="attempt.diagnostics?.request_outcome" class="final-attempt-label">{{ t('finalAttempt') }}</small></div>
        <small class="attempt-meta">{{ attempt.provider }} · {{ formatDuration(attempt.duration_ms) }} · {{ t('upstream') }} {{ httpStatusLabel(attempt.upstream_status) }} · {{ timingLabel(attemptDeliveryMode(attempt)) }} {{ formatDuration(attempt.ttft_ms) }}</small>
        <p v-if="attempt.diagnostics?.error_code" class="attempt-reason">{{ diagnosticReason(attempt.diagnostics.error_code) }}</p>
        <p v-if="attempt.reasoning" class="diagnostic-note reasoning-trace">{{ attemptTrace(attempt.reasoning) }}</p>
        <details class="attempt-diagnostics attempt-reasoning">
          <summary>{{ t('reasoningParameters') }} · {{ attempt.reasoning ? reasoningDispatchLabel(attempt.reasoning.dispatch_state) : t('historical') }}</summary>
          <template v-if="attempt.reasoning">
            <dl class="detail-grid"><div><dt>{{ t('policyEffort') }}</dt><dd>{{ reasoningEffortLabel(attempt.reasoning.input_effort) }}</dd></div><div><dt>{{ t('mappedEffort') }}</dt><dd>{{ reasoningEffortLabel(attempt.reasoning.mapped_effort) }}</dd></div><div><dt>{{ t('upstreamModel') }}</dt><dd>{{ attempt.reasoning.protocol || t('notRecorded') }} / {{ attempt.reasoning.upstream_model || t('notRecorded') }}</dd></div></dl>
            <p class="diagnostic-note">{{ t('dispatchNote', { status: reasoningDispatchLabel(attempt.reasoning.dispatch_state) }) }}</p>
            <div v-if="attempt.reasoning.capture_state !== 'unavailable' && Object.keys(attempt.reasoning.parameters).length" class="attempt-parameters"><code v-for="(value, path) in attempt.reasoning.parameters" :key="path">{{ path }} = {{ JSON.stringify(value) }}</code></div>
            <p v-else class="diagnostic-note">{{ attempt.reasoning.capture_state === 'unavailable' ? t('parametersMissing') : attempt.reasoning.dispatch_state === 'not_sent' ? t('parametersUnrecorded') : t('parametersOmitted') }}</p>
          </template>
          <p v-else class="diagnostic-note">{{ t('historical') }}</p>
        </details>
        <details class="attempt-diagnostics" :open="Boolean(attempt.diagnostics?.provider_error_message)">
          <summary>{{ t('diagnostics') }}</summary>
          <RequestDiagnostics :diagnostics="attempt.diagnostics" :delivery-mode="attemptDeliveryMode(attempt)" :upstream-status="attempt.upstream_status" :error="attempt.error" />
        </details>
        <div v-if="attempt.parameter_changes?.length" class="attempt-parameters"><b>{{ t('parameterChanges') }}</b><code v-for="(change, index) in attempt.parameter_changes" :key="index">{{ typeof change === 'string' ? change : JSON.stringify(change) }}</code></div>
      </div>
    </li>
    <li v-if="!attempts.length" class="empty-route">{{ t('noAttempts') }}</li>
  </ol>
</template>
