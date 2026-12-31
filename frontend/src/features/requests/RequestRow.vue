<script setup lang="ts">
import { requestsText as t } from '../../i18n/messages/requests.ts'
// One line and one or two notes per cell; stream timing and cache detail live in the detail dialog.
import { computed } from 'vue'
import RequestOutcome from '../../components/RequestOutcome.vue'
import { formatDate, formatDuration, formatNumber, formatRatio } from '../../format.ts'
import { deliveryModeLabel, tpsPresentation } from '../../diagnostics.ts'
import { valueLabel } from '../usage/labels.ts'
import { requestCost } from './cost.ts'
import type { FieldSelection, LogColumn } from './columns.ts'
import { listTrace } from '../../reasoningTrace.ts'
import type { RequestRecord } from '../../types.ts'

const props = defineProps<{ request: RequestRecord; columns: LogColumn[]; selected: FieldSelection }>()
const emit = defineEmits<{ open: [] }>()

const playground = computed(() => props.request.source === 'playground')
// Older records name no final Route; the last attempt is the closest answer.
const attempted = computed(() => (props.request.actual_route ? undefined : props.request.last_attempt))
const route = computed(() => (attempted.value ? t('lastAttempt', { route: attempted.value.route }) : props.request.actual_route ?? '—'))
const provider = computed(() => (attempted.value ? attempted.value.provider : props.request.provider) || '—')

const duration = computed(() => {
  const { state, started_at, duration_ms, ttft_ms, delivery_mode } = props.request
  if (state === 'running') {
    const started = new Date(started_at).getTime()
    return [Number.isFinite(started) ? t('elapsed', { duration: formatDuration(Math.max(0, Date.now() - started)) }) : '—', t('stillRunning')]
  }
  if (state) return ['—', t('noDuration')]
  return [formatDuration(duration_ms), `${delivery_mode === 'nonstream_synthesized' ? t('fullWait') : 'TTFT'} ${formatDuration(ttft_ms)}`]
})

// Input tokens include the cached ones, whatever the protocol. Both must have been reported, so an
// estimated input has no rate.
const cacheHits = computed(() => {
  const { cached_input_tokens: cached, input_tokens: input, usage_quality } = props.request
  const known = cached != null && input && cached <= input && usage_quality !== 'estimated'
  return formatRatio(known ? cached / input : null)
})

const tokens = computed(() => {
  const r = props.request
  const count = (value?: number | null) => (value == null ? '?' : formatNumber(value))
  if (r.input_tokens == null && r.output_tokens == null) return r.audio_duration_seconds == null ? ['—'] : [t('audio', { seconds: r.audio_duration_seconds.toFixed(1) }), t('billedByTime')]
  return [`${count(r.input_tokens)} / ${count(r.output_tokens)}`, [
    !props.selected.reasoningTokens && r.reasoning_tokens && t('reasoningCount', { n: formatNumber(r.reasoning_tokens) }),
    r.audio_input_tokens && t('audioCount', { n: formatNumber(r.audio_input_tokens) }),
    r.usage_quality === 'estimated' && t('estimated'),
  ].filter(Boolean).join(' · ')]
})

const reasoning = computed(() => listTrace(props.request.reasoning, props.request.attempts))
const cost = computed(() => requestCost(props.request))
const speed = computed(() => tpsPresentation(props.request, props.request.delivery_mode === 'nonstream'))
const retryCount = computed(() => props.request.fallback_count > 0 ? formatNumber(props.request.fallback_count) : '')
const countOrDash = (value?: number | null) => value == null ? '—' : formatNumber(value)
</script>

<template>
  <tr class="gw-req-row">
    <td v-for="col in columns" :key="col.id" :data-column="col.id"
      :class="{
        'gw-col-time': col.id === 'time',
        'gw-req-cell': col.flexible,
        'gw-num': col.numeric,
        'gw-pages-tokens': col.id === 'tokens',
        'reasoning-cell': col.id === 'reasoning' && reasoning,
        'align-right': col.id === 'details',
        muted: col.id === 'route' && attempted,
      }">
      <template v-if="col.id === 'time'">{{ formatDate(request.started_at) }}</template>
      <template v-else-if="col.id === 'keyModel'">
        <div class="gw-req-line" :title="request.key_name"><strong>{{ request.key_name }}</strong><span v-if="playground && !selected.source && request.key_name !== 'Playground'" class="gw-tag">Playground</span></div>
        <small class="table-subline gw-mono-meta" :title="request.client_model">{{ request.client_model }}</small>
      </template>
      <template v-else-if="col.id === 'route'">
        <div class="gw-req-line" :title="route">{{ route }}</div>
        <small class="table-subline" :title="provider">{{ provider }}</small>
      </template>
      <template v-else-if="col.id === 'result'">
        <RequestOutcome :success="request.success" :diagnostics="request.diagnostics" :state="request.state" :http-status="request.status_code" :http-prefix="playground ? t('simulated') : ''" show-reason />
        <small v-if="!selected.retries && retryCount" class="table-subline">{{ t('retrySummary', { n: retryCount }) }}</small>
      </template>
      <span v-else-if="col.id === 'endpoint'" class="gw-req-line" :title="request.endpoint">{{ valueLabel('endpoint', request.endpoint || 'unknown') }}</span>
      <template v-else-if="col.id === 'source'">{{ playground ? 'Playground' : t('publicApi') }}</template>
      <template v-else-if="col.id === 'timing'">
        <template v-if="selected.duration">{{ duration[0] }}<small v-if="selected.ttft || request.state" class="table-subline">{{ duration[1] }}</small></template>
        <template v-else>{{ request.state ? '—' : request.delivery_mode === 'nonstream_synthesized' ? duration[1] : formatDuration(request.ttft_ms) }}</template>
      </template>
      <template v-else-if="col.id === 'firstText'">{{ formatDuration(request.first_visible_text_ms) }}</template>
      <template v-else-if="col.id === 'tps'">
        <span :title="speed.description">{{ speed.value }}</span>
        <small v-if="speed.value !== '—'" class="table-subline" :title="speed.description">{{ speed.label }}</small>
      </template>
      <template v-else-if="col.id === 'tokens'">
        {{ tokens[0] }}<small v-if="selected.cache" class="table-subline">{{ t('cacheHits', { value: cacheHits }) }}</small><small v-if="tokens[1]" class="table-subline">{{ tokens[1] }}</small>
      </template>
      <template v-else-if="col.id === 'cache'">{{ cacheHits }}</template>
      <span v-else-if="col.id === 'cost'" :title="cost.title">{{ cost.text }}</span>
      <template v-else-if="col.id === 'reasoningTokens'">{{ countOrDash(request.reasoning_tokens) }}</template>
      <template v-else-if="col.id === 'cacheWrite'">{{ countOrDash(request.cache_write_tokens) }}</template>
      <template v-else-if="col.id === 'reasoning'">
        <template v-if="reasoning">
          <strong :title="reasoning.title">{{ reasoning.text }}</strong>
          <div v-for="tag in reasoning.tags" :key="tag.text" class="table-subline" :title="reasoning.title"><span class="status-pill" :class="`status-pill--${tag.tone}`"><i aria-hidden="true" />{{ tag.text }}</span></div>
        </template>
        <small v-else class="table-subline">{{ t('noHistory') }}</small>
      </template>
      <template v-else-if="col.id === 'retries'">{{ retryCount ? t('fallbackCount', { n: retryCount }) : '—' }}</template>
      <template v-else-if="col.id === 'delivery'">{{ deliveryModeLabel(request.delivery_mode) }}</template>
      <template v-else-if="col.id === 'streamOutcome'">{{ request.stream_outcome ? valueLabel('stream_outcome', request.stream_outcome) : '—' }}</template>
      <button v-else-if="col.id === 'details'" class="text-button" type="button" @click="emit('open')">{{ t('view') }}</button>
    </td>
  </tr>
</template>
