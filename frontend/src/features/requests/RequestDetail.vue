<script setup lang="ts">
import { requestsText as t } from '../../i18n/messages/requests.ts'
import { valueLabel } from '../usage/labels.ts'
import { computed, ref } from 'vue'
import SettingHelp from '../../components/SettingHelp.vue'
import ModalDialog from '../../components/ModalDialog.vue'
import RequestAttemptList from '../../components/RequestAttemptList.vue'
import RequestDiagnostics from '../../components/RequestDiagnostics.vue'
import RequestOutcome from '../../components/RequestOutcome.vue'
import RequestReasoning from '../../components/RequestReasoning.vue'
import { deliveryModeLabel, finalizedAttempt, requestOutcome, timingLabel, tpsPresentation } from '../../diagnostics.ts'
import { formatFullDate, formatDuration, formatNumber } from '../../format.ts'
import type { RequestRecord } from '../../types.ts'

const props = defineProps<{ request: RequestRecord; snapshot: boolean }>()
const emit = defineEmits<{ close: [] }>()

const streamOutcomes = ['complete', 'upstream_interrupted', 'client_canceled', 'failed_before_stream']
const milliseconds = (value?: number | null) => (value == null ? '—' : `${value} ms`)

const playground = computed(() => props.request.source === 'playground')
const outcome = computed(() => requestOutcome(props.request.success, props.request.diagnostics, props.request.state))
const tps = computed(() => tpsPresentation(props.request, props.request.delivery_mode === 'nonstream'))

// The API supplies a string, sometimes truncated in the middle of its JSON.
// Keep the original text and only mount sensitive content when it is opened.
const promptOpen = ref(false)
const responseOpen = ref(false)
const promptText = computed(() => {
  const prompt = props.request.content?.messages
  return typeof prompt === 'string' ? prompt : JSON.stringify(prompt, null, 2)
})

const telemetry = computed(() => {
  const { endpoint, stream_outcome, first_event_ms, first_visible_text_ms } = props.request
  if (!endpoint || endpoint === 'unknown') return []
  if (!stream_outcome || !streamOutcomes.includes(stream_outcome)) return [endpoint]
  return [endpoint, valueLabel('stream_outcome', stream_outcome), t('firstOutput', { event: milliseconds(first_event_ms), text: milliseconds(first_visible_text_ms) })]
})

const usage = computed(() => {
  const { cached_input_tokens, cache_write_tokens, audio_input_tokens, audio_duration_seconds } = props.request
  return [
    props.request.usage_quality === 'estimated' && t('estimated'),
    cached_input_tokens && t('cacheHits', { value: formatNumber(cached_input_tokens) }),
    cache_write_tokens && t('cacheWrite', { n: formatNumber(cache_write_tokens) }),
    audio_input_tokens && t('audioInput', { n: formatNumber(audio_input_tokens) }),
    audio_duration_seconds != null && t('audio', { seconds: audio_duration_seconds.toFixed(1) }),
  ].filter(Boolean)
})

const facts = computed((): Array<[string, string, string?]> => {
  const r = props.request
  const identity: Array<[string, string]> = [
    [t('start'), formatFullDate(r.started_at)], [t('source'), playground.value ? 'Playground' : t('publicApi')],
    [t('key'), r.key_name], [t('clientModel'), r.client_model],
  ]
  // Unfinished log rows use zero as a placeholder for the eventual duration.
  if (r.state) return [...identity, [t('totalTime'), r.state === 'running' ? t('stillRunning') : t('noDuration')]]
  return [
    ...identity,
    [t('finalRoute'), r.actual_route ?? '—', t('routeHelp')],
    [t('delivery'), deliveryModeLabel(r.delivery_mode), t('deliveryHelp')],
    [t('totalTime'), formatDuration(r.duration_ms)],
    [timingLabel(r.delivery_mode), formatDuration(r.ttft_ms), t('timingHelp')],
    [tps.value.label, tps.value.value, tps.value.description],
    [t('tokensDetail'), `${r.input_tokens ?? '?'} / ${r.output_tokens ?? '?'}`, t('tokensHelp')],
    [t('reasoningTokens'), r.reasoning_tokens == null ? t('unknown') : formatNumber(r.reasoning_tokens), t('reasoningTokenHelp')],
    [t('cost'), r.cost ? '$' + r.cost : t('unknown'), t('costHelp')],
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
          :show-missing="false"
          show-downstream
        />
      </section>
      <dl class="detail-grid detail-grid--four">
        <div v-for="[label, value, help] in facts" :key="label">
          <dt>{{ label }}<SettingHelp v-if="help" :label="label" :text="help" /></dt>
          <dd>{{ value }}</dd>
        </div>
      </dl>
      <div v-if="telemetry.length" class="telemetry">
        <span v-for="line in telemetry" :key="line">{{ line }}</span>
      </div>
      <section v-if="usage.length || request.service_tier || request.usage_raw != null" class="gw-pages-usage-detail">
        <span v-for="line in usage" :key="String(line)">{{ line }}</span>
        <span v-if="request.service_tier">service_tier · {{ request.service_tier }}</span>
        <details v-if="request.usage_raw != null" class="gw-pages-usage-raw">
          <summary>{{ t('rawUsage') }}</summary>
          <pre>{{ JSON.stringify(request.usage_raw, null, 2) }}</pre>
        </details>
      </section>
      <RequestReasoning v-if="!request.state || request.reasoning" :reasoning="request.reasoning" :attempts="request.attempts" />
      <section v-if="!request.state || request.attempts.length">
        <h3>
          {{ t('chain') }}<SettingHelp :label="t('chain')" :text="t('chainHelp')" />
          <span v-if="request.fallback_count" class="gw-tag">{{ t('retries', { count: request.fallback_count }) }}</span>
        </h3>
        <RequestAttemptList :attempts="request.attempts" />
      </section>
      <section v-if="request.content">
        <h3>{{ t('content') }}</h3>
        <p class="field-help">{{ t('contentWarning') }}</p>
        <details v-if="request.content.messages != null" class="debug-block request-prompt" @toggle="promptOpen = ($event.currentTarget as HTMLDetailsElement).open">
          <summary>{{ t('prompt') }}</summary>
          <pre v-if="promptOpen">{{ promptText || t('missingContent') }}</pre>
        </details>
        <details class="debug-block request-response" @toggle="responseOpen = ($event.currentTarget as HTMLDetailsElement).open">
          <summary>{{ t('response') }}</summary>
          <pre v-if="responseOpen">{{ request.content.response ?? t('missingContent') }}</pre>
        </details>
      </section>
    </div>
    <template #footer><button class="button button--quiet" type="button" @click="emit('close')">{{ t('close') }}</button></template>
  </ModalDialog>
</template>

<style scoped>
.request-detail > .privacy-note { order: -3; }
.request-detail > .request-result-section { order: -2; }
.request-detail > .detail-grid { order: -1; }
.request-detail dt, .request-detail h3 { display: flex; align-items: center; gap: 2px; overflow-wrap: anywhere; }
.request-detail :deep(.setting-help) { margin-block: -5px; }
.telemetry, .gw-pages-usage-detail { display: flex; flex-wrap: wrap; gap: 6px 16px; font-size: 13px; overflow-wrap: anywhere; }
.gw-pages-usage-raw { flex-basis: 100%; min-width: 0; margin: 0; }
.request-detail .gw-tag { margin-left: 6px; }
</style>
