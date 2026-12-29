<script setup lang="ts">
import { routeText as t } from '../../i18n/messages/routes.ts'
import { computed } from 'vue'
import SettingHelp from '../../components/SettingHelp.vue'
import { formatFullDate } from '../../format.ts'
import AlertRow from './AlertRow.vue'
import ProbeStatus from './ProbeStatus.vue'
import { acknowledgement, alertKinds, isActive, routeLink, type RouteAlert, type RouteHealthReport } from './health.ts'

const props = defineProps<{ report: RouteHealthReport | null; error: string; loading: boolean }>()
const emit = defineEmits<{ stale: []; revisit: [] }>()
const open = computed(() => (props.report?.alerts ?? []).filter(isActive))

function describe(alert: RouteAlert): string {
  const hidden = alert.fallback_hidden_failures ? t('hidden', { count: alert.fallback_hidden_failures }) : ''
  return [
    t('open'),
    alertKinds[alert.kind] ?? alertKinds.attempt_failure,
    alert.kind !== 'catalog_missing' && t('failedAttempts', { failed: alert.failures ?? 0, total: alert.attempts ?? 0, hidden }),
    formatFullDate(alert.opened_at),
  ].filter(Boolean).join(' · ')
}
</script>

<template>
  <p v-if="error" class="inline-warning gw-panel-note" role="alert">{{ error }}</p>
  <p v-else-if="!report && loading" class="muted gw-panel-note" role="status">{{ t('healthLoading') }}</p>
  <section v-if="open.length" class="panel">
    <header class="panel-header">
      <h2>{{ t('activeCount', { count: open.length }) }}</h2>
      <SettingHelp :label="t('alerts')" :text="t('acknowledgeHelp')" />
    </header>
    <ul class="gw-incident-list">
      <AlertRow v-for="alert in open" :key="`${alert.id}:${alert.ack_token ?? ''}`" class="is-open"
        :href="routeLink(alert)" :title="`${alert.provider_name} / ${alert.upstream_model}`" :text="describe(alert)"
        :ack="acknowledgement('route', alert.id, alert.ack_token)" @stale="emit('stale')" @revisit="emit('revisit')">
        <ProbeStatus v-if="alert.probe" :probe="alert.probe" :catalog="alert.kind === 'catalog_missing'" />
      </AlertRow>
    </ul>
  </section>
</template>

<style scoped>
.panel-header { justify-content: flex-start; gap: 2px; }
</style>
