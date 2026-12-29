<script setup lang="ts">
import { diagnosticsText as t } from '../i18n/messages/diagnostics.ts'
import SettingHelp from './SettingHelp.vue'
import { computed } from 'vue'
import { deliveryModeLabel, diagnosticReason, diagnosticSource, diagnosticStage, finishReasonLabel, httpStatusLabel, observedLabel, safeErrorText } from '../diagnostics.ts'
import type { AttemptDiagnostics, DeliveryMode } from '../types.ts'
import { formatDuration } from '../format.ts'

const props = withDefaults(defineProps<{
  diagnostics?: AttemptDiagnostics
  deliveryMode?: DeliveryMode
  upstreamStatus?: number | null
  downstreamStatus?: number | null
  requestId?: string | number
  error?: string | null
  showDownstream?: boolean
  showMissing?: boolean
  downstreamLabel?: string
}>(), { showDownstream: false, showMissing: true })
const reason = computed(() => diagnosticReason(props.diagnostics?.error_code))
const safeError = computed(() => safeErrorText(props.error))
const providerError = computed(() => safeErrorText(props.diagnostics?.provider_error_message))
const finishReasons = computed(() => Object.entries(props.diagnostics?.stream?.finish_reasons ?? {}).sort(([a], [b]) => a.localeCompare(b, undefined, { numeric: true })))
// The stream limits count from the attempt's start and restart with every useful output.
const progress = computed((): Array<[string, number | undefined, string]> => {
  const stream = props.diagnostics?.stream
  return [[t('progressFirst'), stream?.progress_first_ms, ' ms'], [t('progressLast'), stream?.progress_last_ms, ' ms'], [t('progressEvents'), stream?.progress_events, ''], [t('idleTimeout'), stream?.idle_timeout_ms, ' ms']]
})
const hasError = computed(() => Boolean(props.diagnostics?.error_stage || props.diagnostics?.error_source || props.diagnostics?.error_code))
const mode = computed(() => props.deliveryMode ?? props.diagnostics?.stream?.delivery_mode)
</script>

<template>
  <div class="request-diagnostics">
    <p v-if="mode === 'nonstream_synthesized'" class="inline-warning">{{ t('fallbackNote', { mode: deliveryModeLabel(mode) }) }}</p>
    <p v-if="!diagnostics && showMissing" class="diagnostic-note">{{ t('noDiagnostics') }}</p>
    <p v-if="reason" class="diagnostic-reason">{{ reason }}</p>
    <div v-if="providerError" class="provider-error-detail">
      <h4>{{ t('providerError') }}</h4>
      <p>{{ providerError }}</p>
    </div>
    <dl class="diagnostic-grid">
      <div>
        <dt>{{ t('upstreamHttp') }}<SettingHelp :label="t('upstreamHttp')" :text="t('upstreamHttpHelp')" /></dt>
        <dd>{{ httpStatusLabel(upstreamStatus) }}</dd>
      </div>
      <div v-if="showDownstream">
        <dt>{{ downstreamLabel ?? t('downstreamHttp') }}<SettingHelp :label="downstreamLabel ?? t('downstreamHttp')" :text="t('downstreamHelp')" /></dt>
        <dd>{{ httpStatusLabel(downstreamStatus) }}</dd>
      </div>
      <div v-if="requestId !== undefined">
        <dt>{{ t('requestId') }}<SettingHelp :label="t('requestId')" :text="t('idHelp')" /></dt>
        <dd class="mono">{{ requestId }}</dd>
      </div>
      <template v-if="diagnostics">
        <template v-if="hasError">
          <div><dt>{{ t('stage') }}</dt><dd>{{ diagnosticStage(diagnostics.error_stage) }}</dd></div>
          <div><dt>{{ t('source') }}</dt><dd>{{ diagnosticSource(diagnostics.error_source) }}</dd></div>
          <div><dt>{{ t('code') }}</dt><dd class="mono">{{ diagnostics.error_code || t('none') }}</dd></div>
        </template>
        <div v-if="diagnostics.upstream_request_id || hasError"><dt>{{ t('upstreamRequestId') }}</dt><dd class="mono">{{ diagnostics.upstream_request_id || t('notRecorded') }}</dd></div>
        <div v-if="diagnostics.provider_error_code"><dt>{{ t('providerCode') }}</dt><dd class="mono">{{ diagnostics.provider_error_code }}</dd></div>
      </template>
    </dl>
    <details v-if="diagnostics?.stream" class="stream-details" :open="hasError">
      <summary>{{ t('streamDetails') }}</summary>
      <dl class="diagnostic-grid">
        <div v-for="([label, value, unit], index) in progress" :key="index">
          <dt>{{ label }}<SettingHelp v-if="index === 0" :label="label" :text="t('progressHelp')" /></dt>
          <dd>{{ value === undefined ? t('notRecorded') : `${value}${unit}` }}</dd>
        </div>
      </dl>
      <div v-if="diagnostics.stream.timing_version === 1" class="stream-evidence">
        <h4>{{ t('attemptTiming') }}<SettingHelp :label="t('attemptTiming')" :text="t('timingNote')" /></h4>
        <dl class="diagnostic-grid">
          <div><dt>{{ t('headersReceived') }}</dt><dd>{{ formatDuration(diagnostics.stream.headers_ms) }}</dd></div>
          <div><dt>{{ t('eventReceived') }}</dt><dd>{{ formatDuration(diagnostics.stream.first_event_ms) }}</dd></div>
          <div><dt>{{ t('firstOutput') }}</dt><dd>{{ formatDuration(diagnostics.stream.output_first_ms) }}</dd></div>
          <div><dt>{{ t('lastOutput') }}</dt><dd>{{ formatDuration(diagnostics.stream.output_last_ms) }}</dd></div>
          <div><dt>{{ t('outputEvents') }}</dt><dd>{{ diagnostics.stream.output_events ?? t('notRecorded') }}</dd></div>
          <div><dt>{{ t('observedReasoning') }}</dt><dd>{{ observedLabel(diagnostics.stream.reasoning_observed) }}</dd></div>
        </dl>
      </div>
      <div class="stream-evidence">
        <h4>{{ t('streamCompletion') }}<SettingHelp :label="t('streamCompletion')" :text="t('completionNote')" /></h4>
        <dl class="diagnostic-grid">
          <div><dt>{{ t('choicesExpected') }}</dt><dd>{{ diagnostics.stream.expected_choices ?? t('notRecorded') }}</dd></div>
          <div><dt>{{ t('choicesFinished') }}</dt><dd>{{ observedLabel(diagnostics.stream.all_choices_finished) }}</dd></div>
          <div><dt>{{ t('usageReceived') }}</dt><dd>{{ observedLabel(diagnostics.stream.usage_received) }}</dd></div>
          <div><dt>{{ t('terminal') }}</dt><dd>{{ observedLabel(diagnostics.stream.terminal_received) }}</dd></div>
          <div><dt>{{ t('forwarded') }}</dt><dd>{{ observedLabel(diagnostics.stream.completion_forwarded) }}</dd></div>
        </dl>
        <ul v-if="finishReasons.length" class="finish-reasons">
          <li v-for="[choice, finishReason] in finishReasons" :key="choice">
            <span>{{ t('choice', { index: choice }) }}</span><code>{{ finishReasonLabel(finishReason) }}</code>
          </li>
        </ul>
        <p v-else class="diagnostic-note">{{ t('noFinishReason') }}</p>
      </div>
    </details>
    <details v-if="safeError" class="diagnostic-error" :open="!reason && !providerError">
      <summary>{{ t('safeError') }}</summary>
      <p>{{ safeError }}</p>
    </details>
  </div>
</template>

<style scoped>
.diagnostic-grid dt, .stream-evidence h4 { display: flex; align-items: center; overflow-wrap: anywhere; }
:deep(.setting-help) { margin-block: -5px; }
.stream-details > summary { cursor: pointer; color: var(--accent-dark); font-size: 13px; font-weight: 600; }
.stream-details, .diagnostic-error, .provider-error-detail { overflow-wrap: anywhere; }
</style>
