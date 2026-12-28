<script setup lang="ts">
import { routeText as t } from '../../i18n/messages/routes.ts'
import { computed } from 'vue'
import { formatFullDate } from '../../format.ts'
import { alertKinds, type RouteAlert, type RouteHealthReport } from './health.ts'

const props = defineProps<{ report: RouteHealthReport | null; error: string; loading: boolean }>()
const emit = defineEmits<{ reload: [] }>()

const isOpen = (alert: RouteAlert) => !alert.closed_at && !alert.recovered_at
const alerts = computed(() => props.report?.alerts ?? [])
const open = computed(() => alerts.value.filter(isOpen))
const shown = computed(() => [...open.value, ...alerts.value.filter((alert) => !isOpen(alert))].slice(0, 12))
const notice = computed(() => props.error || (!props.report ? t('healthLoading') : shown.value.length ? '' : t('noAlerts')))

function describe(alert: RouteAlert): string {
  const hidden = alert.fallback_hidden_failures ? t('hidden', { count: alert.fallback_hidden_failures }) : ''
  return [
    alert.recovered_at ? t('recovered', { time: formatFullDate(alert.recovered_at) }) : alert.closed_at ? t('closed') : t('open'),
    alertKinds[alert.kind] ?? alertKinds.attempt_failure,
    alert.kind !== 'catalog_missing' && t('failedAttempts', { failed: alert.failures ?? 0, total: alert.attempts ?? 0, hidden }),
    formatFullDate(alert.opened_at),
  ].filter(Boolean).join(' · ')
}
</script>

<template>
  <section class="panel">
    <header class="panel-header">
      <div><p class="eyebrow">Route health</p><h2>{{ open.length ? t('activeCount', { count: open.length }) : t('alerts') }}</h2></div>
      <button class="button button--small button--secondary" type="button" :disabled="loading" @click="emit('reload')">{{ t('refresh') }}</button>
    </header>
    <p v-if="notice" class="muted gw-panel-note">{{ notice }}</p>
    <ul v-else class="gw-incident-list">
      <li v-for="alert in shown" :key="alert.id" :class="isOpen(alert) ? 'is-open' : 'is-closed'"><strong>{{ alert.provider_name }} / {{ alert.upstream_model }}</strong><span class="table-subline">{{ describe(alert) }}</span></li>
    </ul>
  </section>
</template>
