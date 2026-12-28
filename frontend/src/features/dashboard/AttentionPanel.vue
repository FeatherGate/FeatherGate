<script setup lang="ts">
import { dashboardText as t } from '../../i18n/messages/dashboard.ts'
import { computed, shallowRef, watch } from 'vue'
import { useLatestRead } from '../../useLatestRead.ts'
import { api } from '../../api.ts'
import { normalizeProviders, normalizeRoutes } from '../../normalize.ts'
import type { DashboardData, Provider, Route } from '../../types.ts'
import type { RouteHealthReport } from '../routes/health.ts'
import { attentionItems } from './attention.ts'

const props = defineProps<{ dashboard: DashboardData }>()
const snapshot = shallowRef<{ report: RouteHealthReport; routes: Route[]; providers: Provider[]; now: number }>()
const items = computed(() => {
  const data = snapshot.value
  return data ? attentionItems(data.report, data.routes, data.providers, data.now) : []
})
const sources = useLatestRead()

// Each source may fail on its own; the dashboard itself has its own loading and error state.
async function load() {
  const signal = sources.start()
  const read = <T>(path: string, normalize: (payload: unknown) => T, missing: T) => api<unknown>(path, { signal }).then(normalize).catch(() => missing)
  const [report, routes, providers] = await Promise.all([
    read('/route-health', (payload) => (payload ?? {}) as RouteHealthReport, {}), read('/routes', normalizeRoutes, []), read('/providers', normalizeProviders, []),
  ])
  if (!signal.aborted) snapshot.value = { report, routes, providers, now: Date.now() }
}

watch(() => props.dashboard, load, { immediate: true })
</script>

<template>
  <section v-if="items.length" class="panel gw-pages-attention" :aria-label="t('attention')">
    <header class="panel-header">
      <h2>{{ t('attentionCount', { n: items.length }) }}</h2>
      <div class="gw-pages-attention-links"><a class="text-button" href="#/routes">{{ t('viewRoutes') }}</a><a class="text-button" href="#/providers">{{ t('viewProviders') }}</a></div>
    </header>
    <ul class="gw-pages-attention-list"><li v-for="item in items" :key="item.key"><strong>{{ item.title }}</strong><span class="table-subline" :title="item.fullText">{{ item.text }}</span></li></ul>
  </section>
</template>
