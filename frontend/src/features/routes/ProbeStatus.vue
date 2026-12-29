<script setup lang="ts">
import { computed } from 'vue'
import { formatDate } from '../../format.ts'
import { routeText as t } from '../../i18n/messages/routes.ts'
import type { RouteProbe } from './health.ts'

const props = defineProps<{ probe: RouteProbe; catalog: boolean }>()
const phases = {
  scheduled: 'probeScheduled', checking: 'probeChecking', exhausted: 'probeExhausted', daily_limit: 'probeDaily',
  disabled: 'probeDisabled', waiting: 'probeWaiting', manual: 'probeManual', confirming: 'probeConfirming', cooldown: 'probeCooldown',
} as const
const results = {
  ok: 'probeOK', missing: 'probeMissing', unsupported: 'unsupported', invalid: 'probeInvalid', http_error: 'probeHTTP',
  network_error: 'probeNetwork', timeout: 'probeTimeout', incomplete: 'probeIncomplete', too_large: 'probeTooLarge',
  stale: 'probeStale', reserved: 'probeReserved',
} as const

function kindLabel(kind: RouteProbe['kind']) {
  switch (kind) {
    case 'catalog': return t('probeCatalog')
    case 'text': return t('probeText')
    case 'stream': return t('probeStream')
  }
}

const isText = (kind: RouteProbe['kind']) => kind === 'text' || kind === 'stream'
const notes = computed(() => {
  const { kind, next_kind } = props.probe
  return [
    (props.catalog || kind === 'catalog' || next_kind === 'catalog') && t('probeCatalogNote'),
    (isText(kind) || isText(next_kind)) && t('probeTextNote'),
  ].filter(Boolean).join(' ')
})
const summary = computed(() => {
  const p = props.probe
  const count = Number.isSafeInteger(p.attempts) && p.attempts >= 0 && Number.isSafeInteger(p.limit) && p.limit > 0
    ? `${p.attempts} / ${p.limit}` : '—'
  return [
    t('probeTotal', { count }),
    typeof p.phase === 'string' && Object.hasOwn(phases, p.phase) ? t(phases[p.phase as keyof typeof phases]) : t('unknown'),
    typeof p.last_at === 'string' && p.last_at && [
      t(p.phase === 'checking' ? 'probeCurrent' : 'probeLast'), kindLabel(p.kind), formatDate(p.last_at),
    ].filter(Boolean).join(' '),
    typeof p.status === 'string' && p.status && (Object.hasOwn(results, p.status) ? t(results[p.status as keyof typeof results]) : t('unknown')),
    typeof p.http_status === 'number' && p.http_status >= 100 && p.http_status < 600 && `HTTP ${p.http_status}`,
    typeof p.next_at === 'string' && p.next_at && [
      t('probeNext'), kindLabel(p.next_kind), formatDate(p.next_at),
    ].filter(Boolean).join(' '),
    p.next_at && isText(p.next_kind) && t('probePaid'),
  ].filter(Boolean).join(' · ')
})
</script>

<template>
  <span class="probe-status">
    <span>{{ summary }}</span>
    <span v-if="notes">{{ notes }}</span>
  </span>
</template>

<style scoped>
.probe-status { display: grid; gap: 2px; margin-top: 4px; }
.probe-status > :first-child { color: var(--gw-ink-2); }
</style>
