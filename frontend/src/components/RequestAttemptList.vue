<script setup lang="ts">
import { diagnosticsText as t } from '../i18n/messages/diagnostics.ts'
import SettingHelp from './SettingHelp.vue'
import StatusPill from './StatusPill.vue'
import RequestDiagnostics from './RequestDiagnostics.vue'
import { attemptDeliveryMode, attemptOutcome, deliveryModeLabel, diagnosticReason, httpStatusLabel, reasoningDispatchLabel, reasoningEffortLabel, timingLabel } from '../diagnostics.ts'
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
        <div class="attempt-meta">
          <span>{{ attempt.provider }}</span>
          <span>{{ formatDuration(attempt.duration_ms) }}</span>
          <span>{{ t('upstream') }} {{ httpStatusLabel(attempt.upstream_status) }}</span>
          <span v-if="attempt.ttft_ms != null">{{ timingLabel(attemptDeliveryMode(attempt)) }} {{ formatDuration(attempt.ttft_ms) }}</span>
        </div>
        <p v-if="attemptDeliveryMode(attempt) === 'nonstream_synthesized'" class="inline-warning">{{ deliveryModeLabel('nonstream_synthesized') }}</p>
        <p v-if="attempt.diagnostics?.error_code" class="attempt-reason">{{ diagnosticReason(attempt.diagnostics.error_code) }}</p>
        <p v-if="attempt.reasoning" class="diagnostic-note reasoning-trace">{{ attemptTrace(attempt.reasoning) }}</p>
        <p v-else class="diagnostic-note">{{ t('reasoning') }} · {{ t('historical') }}</p>
        <details v-if="attempt.reasoning" class="attempt-diagnostics attempt-reasoning">
          <summary>{{ t('reasoningParameters') }} · {{ reasoningDispatchLabel(attempt.reasoning.dispatch_state) }}</summary>
          <dl class="detail-grid">
            <div><dt>{{ t('policyEffort') }}</dt><dd>{{ reasoningEffortLabel(attempt.reasoning.input_effort) }}</dd></div>
            <div>
              <dt>{{ t('mappedEffort') }}<SettingHelp :label="t('mappedEffort')" :text="t('dispatchNote', { status: reasoningDispatchLabel(attempt.reasoning.dispatch_state) })" /></dt>
              <dd>{{ reasoningEffortLabel(attempt.reasoning.mapped_effort) }}</dd>
            </div>
            <div><dt>{{ t('upstreamModel') }}</dt><dd>{{ attempt.reasoning.protocol || t('notRecorded') }} / {{ attempt.reasoning.upstream_model || t('notRecorded') }}</dd></div>
          </dl>
          <div v-if="attempt.reasoning.capture_state !== 'unavailable' && Object.keys(attempt.reasoning.parameters).length" class="attempt-parameters">
            <code v-for="(value, path) in attempt.reasoning.parameters" :key="path">{{ path }} = {{ JSON.stringify(value) }}</code>
          </div>
          <p v-else class="diagnostic-note">{{ attempt.reasoning.capture_state === 'unavailable' ? t('parametersMissing') : attempt.reasoning.dispatch_state === 'not_sent' ? t('parametersUnrecorded') : t('parametersOmitted') }}</p>
        </details>
        <details class="attempt-diagnostics" :open="Boolean(attempt.diagnostics?.provider_error_message || (attempt.error && !attempt.diagnostics?.error_code))">
          <summary>{{ t('diagnostics') }}</summary>
          <RequestDiagnostics :diagnostics="attempt.diagnostics" :delivery-mode="attemptDeliveryMode(attempt)" :upstream-status="attempt.upstream_status" :error="attempt.error" />
        </details>
        <div v-if="attempt.parameter_changes?.length" class="attempt-parameters"><b>{{ t('parameterChanges') }}</b><code v-for="(change, index) in attempt.parameter_changes" :key="index">{{ typeof change === 'string' ? change : JSON.stringify(change) }}</code></div>
      </div>
    </li>
    <li v-if="!attempts.length" class="empty-route">{{ t('noAttempts') }}</li>
  </ol>
</template>

<style scoped>
.attempt-meta { display: flex; flex-wrap: wrap; gap: 2px 12px; }
.attempt-main { overflow-wrap: anywhere; }
.attempt-reasoning dl { margin-top: 8px; }
.attempt-reasoning dt { display: flex; align-items: center; }
.attempt-reasoning :deep(.setting-help) { margin-block: -5px; }
.attempt-main .reasoning-trace { font-size: 12.5px; color: var(--ink-soft); }
@media (max-width: 540px) {
  .attempt-list > li { grid-template-columns: 22px minmax(0, 1fr); gap: 8px; padding: 10px; }
  .attempt-reasoning dl { grid-template-columns: minmax(0, 1fr); }
}
</style>
