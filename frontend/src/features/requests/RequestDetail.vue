<script setup lang="ts">
import { requestsText as t } from '../../i18n/messages/requests.ts'
import { valueLabel } from '../usage/labels.ts'
import { computed } from 'vue'
import ModalDialog from '../../components/ModalDialog.vue'
import RequestAttemptList from '../../components/RequestAttemptList.vue'
import RequestDiagnostics from '../../components/RequestDiagnostics.vue'
import RequestOutcome from '../../components/RequestOutcome.vue'
import RequestReasoning from '../../components/RequestReasoning.vue'
import { deliveryModeLabel, finalizedAttempt, requestOutcome, timingLabel, tpsPresentation } from '../../diagnostics.ts'
import { formatDate, formatDuration, formatNumber } from '../../format.ts'
import type { RequestRecord } from '../../types.ts'

const props = defineProps<{ request: RequestRecord; snapshot: boolean }>()
const emit = defineEmits<{ close: [] }>()

const streamOutcomes = ['complete', 'upstream_interrupted', 'client_canceled', 'failed_before_stream']
const milliseconds = (value?: number | null) => (value == null ? '—' : `${value} ms`)

const playground = computed(() => props.request.source === 'playground')
const outcome = computed(() => requestOutcome(props.request.success, props.request.diagnostics, props.request.state))
const tps = computed(() => tpsPresentation(props.request))

const telemetry = computed(() => {
  const { endpoint, stream_outcome, first_event_ms, first_visible_text_ms } = props.request
  if (!endpoint || endpoint === 'unknown') return []
  if (!stream_outcome || !streamOutcomes.includes(stream_outcome)) return [endpoint]
  return [endpoint, valueLabel('stream_outcome', stream_outcome), t('firstOutput', { event: milliseconds(first_event_ms), text: milliseconds(first_visible_text_ms) })]
})

const usage = computed(() => {
  const { cached_input_tokens, cache_write_tokens, audio_input_tokens, audio_duration_seconds } = props.request
  return [
    cached_input_tokens && t('cacheHits', { value: formatNumber(cached_input_tokens) }),
    cache_write_tokens && t('cacheWrite', { n: formatNumber(cache_write_tokens) }),
    audio_input_tokens && t('audioInput', { n: formatNumber(audio_input_tokens) }),
    audio_duration_seconds != null && t('audio', { seconds: audio_duration_seconds.toFixed(1) }),
  ].filter(Boolean)
})

const facts = computed((): Array<[string, string]> => {
  const r = props.request
  return [
    [t('time'), formatDate(r.started_at)], [t('source'), playground.value ? 'Playground' : t('publicApi')], [t('key'), r.key_name], [t('clientModel'), r.client_model],
    [t('finalRoute'), r.actual_route ?? '—'], [t('delivery'), deliveryModeLabel(r.delivery_mode)], [t('totalTime'), formatDuration(r.duration_ms)], [timingLabel(r.delivery_mode), formatDuration(r.ttft_ms)],
    [tps.value.label, tps.value.value], ['Usage', `${r.input_tokens ?? '?'} / ${r.output_tokens ?? '?'}`], [t('cost'), r.cost ? `$${r.cost}` : 'Unknown'],
  ]
})
</script>

<template>
  <ModalDialog wide :title="t('detailTitle')" @close="emit('close')">
    <div class="request-detail">
      <p v-if="snapshot" class="privacy-note" role="status">{{ t('snapshot') }}</p>
      <section class="request-result-section">
        <div class="diagnostic-section-heading"><h3>{{ t('requestResult') }}</h3><RequestOutcome :success="request.success" :diagnostics="request.diagnostics" :state="request.state" :show-http="false" /></div>
        <p v-if="!snapshot || request.state !== 'running'" class="diagnostic-note">{{ outcome.description }}</p>
        <RequestDiagnostics
          :diagnostics="request.diagnostics"
          :delivery-mode="request.delivery_mode"
          :upstream-status="finalizedAttempt(request.attempts)?.upstream_status"
          :downstream-status="request.status_code"
          :downstream-label="playground ? t('simulatedHttp') : t('downstreamHttp')"
          :request-id="request.id"
          :error="request.error_code"
          show-downstream
        />
      </section>
      <div v-if="telemetry.length" class="privacy-note"><div v-for="line in telemetry" :key="line" class="table-subline">{{ line }}</div></div>
      <section class="gw-pages-usage-detail">
        <small v-for="line in usage" :key="String(line)" class="table-subline">{{ line }}</small>
        <p v-if="request.service_tier">service_tier · {{ request.service_tier }}</p>
        <details v-if="request.usage_raw != null" class="gw-pages-usage-raw"><summary>{{ t('rawUsage') }}</summary><pre>{{ JSON.stringify(request.usage_raw, null, 2) }}</pre></details>
      </section>
      <dl class="detail-grid detail-grid--four"><div v-for="[label, value] in facts" :key="label"><dt>{{ label }}</dt><dd>{{ value }}</dd></div></dl>
      <p class="diagnostic-note">{{ tps.description }}</p>
      <p class="diagnostic-note">{{ t('reasoningTokens', { tokens: request.reasoning_tokens ?? t('unknown') }) }}</p>
      <RequestReasoning :reasoning="request.reasoning" :attempts="request.attempts" />
      <section><h3>{{ t('chain') }}</h3><RequestAttemptList :attempts="request.attempts" /></section>
      <section v-if="request.content">
        <h3>{{ t('content') }}</h3>
        <details open class="debug-block"><summary>Messages</summary><pre>{{ JSON.stringify(request.content.messages, null, 2) }}</pre></details>
        <details class="debug-block"><summary>Response</summary><pre>{{ request.content.response }}</pre></details>
        <small>{{ t('expires') }}</small>
      </section>
    </div>
    <template #footer><button class="button button--quiet" type="button" @click="emit('close')">{{ t('close') }}</button></template>
  </ModalDialog>
</template>
