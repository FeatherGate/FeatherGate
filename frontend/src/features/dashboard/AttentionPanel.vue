<script setup lang="ts">
import { computed, onMounted, shallowRef, watch } from 'vue'
import { dashboardText as t } from '../../i18n/messages/dashboard.ts'
import { routeText } from '../../i18n/messages/routes.ts'
import SettingHelp from '../../components/SettingHelp.vue'
import { useLatestRead } from '../../useLatestRead.ts'
import { reportRows } from '../../reportRows.ts'
import { api } from '../../api.ts'
import { normalizeProviders, normalizeRoutes } from '../../normalize.ts'
import type { DashboardData, Provider, Route } from '../../types.ts'
import AlertRow from '../routes/AlertRow.vue'
import { useRouteHealth } from '../routes/useRouteHealth.ts'
import { attentionItems } from './attention.ts'

const props = defineProps<{ dashboard: DashboardData }>()
const { report, error, refresh, changed, stale } = useRouteHealth()
const snapshot = shallowRef<{ routes?: Route[]; providers?: Provider[] }>()
const items = computed(() => {
  // A failed read cannot tell whether a stored sync error was already acknowledged.
  // Use the legacy fallback only after a valid report from an older gateway.
  if (!report.value || (!snapshot.value && !report.value.provider_alerts)) return []
  return attentionItems(report.value, snapshot.value?.routes ?? [], snapshot.value?.providers ?? [])
})
const missing = computed(() => {
  const names = []
  if (error.value) names.push(t('healthSource'))
  if (snapshot.value && !snapshot.value.routes) names.push(t('routesSource'))
  if (snapshot.value && !snapshot.value.providers) names.push(t('providersSource'))
  return names.join(t('separator'))
})
const sources = useLatestRead()

// Manual dashboard refreshes still check each source independently. The timer
// refreshes only route health, which includes provider alerts on newer gateways.
async function load() {
  void refresh()
  const signal = sources.start()
  const read = <T>(path: string, normalize: (payload: unknown) => T) =>
    api<unknown>(path, { signal }).then(normalize).catch(() => undefined)
  const [routes, providers] = await Promise.all([
    read('/routes', payload => normalizeRoutes(reportRows(payload))),
    read('/providers', payload => normalizeProviders(reportRows(payload))),
  ])
  if (!signal.aborted) snapshot.value = { routes, providers }
}

onMounted(load)
watch(() => props.dashboard, load)
</script>

<template>
  <p v-if="missing" class="inline-warning attention-warning" role="status">{{ t('readFailure', { sources: missing }) }}</p>
  <p v-if="changed" class="inline-warning ack-error" role="alert">{{ routeText('ackChanged') }}</p>
  <section v-if="items.length" class="panel gw-pages-attention" :aria-label="t('attention')">
    <header class="panel-header">
      <div class="attention-heading">
        <h2>{{ t('attentionCount', { n: items.length }) }}</h2>
        <SettingHelp :label="t('attention')" :text="t('attentionHelp')" />
      </div>
    </header>
    <ul class="gw-pages-attention-list">
      <AlertRow v-for="item in items" :key="`${item.key}:${item.ack?.ack_token ?? ''}`" :href="item.href" :title="item.title" :text="item.text" :full-text="item.fullText" :ack="item.ack" @stale="stale" />
    </ul>
  </section>
</template>

<style scoped>
.gw-pages-attention-list { --alert-title-color: var(--ink); }
.attention-heading { display: flex; align-items: center; gap: 2px; }
</style>
