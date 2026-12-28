<script setup lang="ts">
import { requestsText as t } from '../../i18n/messages/requests.ts'
// One line and one or two notes per cell; stream timing and cache detail live in the detail dialog.
import { computed } from 'vue'
import RequestOutcome from '../../components/RequestOutcome.vue'
import { formatDate, formatDuration, formatNumber, formatRatio } from '../../format.ts'
import { listTrace } from '../../reasoningTrace.ts'
import type { RequestRecord } from '../../types.ts'

const props = defineProps<{ request: RequestRecord }>()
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
  return t('cacheHits', { value: formatRatio(known ? cached / input : null) })
})

const tokens = computed(() => {
  const r = props.request
  const count = (value?: number | null) => (value == null ? '?' : formatNumber(value))
  if (r.input_tokens == null && r.output_tokens == null) return r.audio_duration_seconds == null ? ['—'] : [t('audio', { seconds: r.audio_duration_seconds.toFixed(1) }), t('billedByTime')]
  return [`${count(r.input_tokens)} / ${count(r.output_tokens)}`, [
    r.reasoning_tokens && t('reasoningCount', { n: formatNumber(r.reasoning_tokens) }),
    r.audio_input_tokens && t('audioCount', { n: formatNumber(r.audio_input_tokens) }),
    r.usage_quality !== 'real' && t('estimated'),
  ].filter(Boolean).join(' · ')]
})

const reasoning = computed(() => listTrace(props.request.reasoning, props.request.attempts))
</script>

<template>
  <tr class="gw-req-row">
    <td class="gw-col-time">{{ formatDate(request.started_at) }}</td>
    <td class="gw-req-cell">
      <div class="gw-req-line"><strong>{{ request.key_name }}</strong><span v-if="playground && request.key_name !== 'Playground'" class="gw-tag">Playground</span></div>
      <small class="table-subline gw-mono-meta" :title="request.client_model">{{ request.client_model }}</small>
    </td>
    <td class="gw-req-cell" :class="{ muted: attempted }">
      <div class="gw-req-line" :title="route">{{ route }}</div>
      <small class="table-subline">{{ provider }}</small>
    </td>
    <td><RequestOutcome :success="request.success" :diagnostics="request.diagnostics" :state="request.state" :http-status="request.status_code" :http-prefix="playground ? t('simulated') : ''" show-reason /></td>
    <td class="gw-num">{{ duration[0] }}<small class="table-subline">{{ duration[1] }}</small></td>
    <td class="gw-num gw-pages-tokens">{{ tokens[0] }}<small class="table-subline">{{ cacheHits }}</small><small v-if="tokens[1]" class="table-subline">{{ tokens[1] }}</small></td>
    <td class="gw-num">{{ request.fallback_count ? t('fallbackCount', { n: formatNumber(request.fallback_count) }) : '—' }}</td>
    <td v-if="reasoning" class="reasoning-cell" :title="reasoning.title">
      <strong>{{ reasoning.text }}</strong>
      <div v-for="tag in reasoning.tags" :key="tag.text" class="table-subline"><span class="status-pill" :class="`status-pill--${tag.tone}`"><i aria-hidden="true" />{{ tag.text }}</span></div>
    </td>
    <td v-else><small class="table-subline">{{ t('noHistory') }}</small></td>
    <td class="align-right"><button class="text-button" type="button" @click="emit('open')">{{ t('view') }}</button></td>
  </tr>
</template>
