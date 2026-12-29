<script setup lang="ts">
import { usageText as t } from '../i18n/messages/usage.ts'
import { businessTimeZone } from '../i18n/time.ts'
import { computed, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { api } from '../api.ts'
import { useLatestRead } from '../useLatestRead.ts'
import PageHeader from '../components/PageHeader.vue'
import SettingHelp from '../components/SettingHelp.vue'
import { bucketSummaries, dimensionOptions, dimensions } from '../features/usage/labels.ts'
import { metrics, type MetricKey } from '../features/usage/metrics.ts'
import type { Dimension, UsageData } from '../features/usage/types.ts'
import UsageChart from '../features/usage/UsageChart.vue'
import UsageComposition from '../features/usage/UsageComposition.vue'
import UsageSelect from '../features/usage/UsageSelect.vue'
import UsageSummary from '../features/usage/UsageSummary.vue'
import UsageTable from '../features/usage/UsageTable.vue'
import UsageToolbar from '../features/usage/UsageToolbar.vue'
import { upgradeLegacyNames } from '../features/usage/names.ts'
import { readView, usageQuery, viewHash, withFilter, type UsageView } from '../features/usage/view.ts'
import { errorMessage } from '../format.ts'

const metricOptions = computed(() => Object.entries(metrics).map(([key, { label }]): [string, string] => [key, label]))

const view = reactive<UsageView>(readView(window.location.hash))
// Keep a failed refresh of the same query visible. A new query must never
// combine the previous table's rows with the new grouping or filters.
const queryKey = computed(() => JSON.stringify({ ...view, sort: undefined, desc: undefined }))
const last = ref<{ key: string; result: UsageData } | null>(null)
const data = computed(() => last.value?.key === queryKey.value ? last.value.result : null)
const loading = ref(false)
const error = shallowRef<unknown>()
const read = useLatestRead()

function change(next: Partial<UsageView>) {
  Object.assign(view, next)
  if (view.legacyNames && next.filters) Object.assign(view, upgradeLegacyNames(view.filters))
}

function selectMetric(metric: MetricKey) {
  change({ metric, sort: '' })
}

function pickSeries(value: string) {
  if (view.split) change({ filters: withFilter(view.filters, view.split, value), split: '' })
}

function writeHash() {
  const hash = viewHash(view)
  if (window.location.hash !== hash) window.history.replaceState(window.history.state, '', hash)
}

async function load() {
  const signal = read.start()
  const key = queryKey.value
  loading.value = true
  error.value = undefined
  try {
    writeHash()
    const result = await api<UsageData>(`/usage?${usageQuery(view)}`, { signal })
    if (!signal.aborted) last.value = { key, result }
  } catch (reason) {
    if (!signal.aborted) error.value = reason
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

// A pasted or bookmarked link opened while this page is showing. The page's own updates use
// replaceState, which never fires hashchange.
function followHash() {
  if (window.location.hash.startsWith('#/usage')) change(readView(window.location.hash))
}

// Sorting happens in the browser, so it changes the link without a request.
watch(queryKey, load)
watch(() => [view.sort, view.desc], writeHash)
onMounted(() => {
  window.addEventListener('hashchange', followHash)
  void load()
})
onBeforeUnmount(() => window.removeEventListener('hashchange', followHash))
</script>

<template>
  <div class="gw-usage">
    <PageHeader :title="t('title')" :description="t('calendar', { zone: businessTimeZone })">
      <template #actions><button type="button" class="button button--secondary" @click="load">{{ t('refresh') }}</button></template>
    </PageHeader>
    <UsageToolbar :view="view" :data="data" :loading="loading" @change="change" />
    <p v-if="error" class="form-error" role="alert">{{ errorMessage(error) }}</p>
    <template v-if="data">
      <UsageSummary :totals="data.totals" :previous="data.previous" :metric="view.metric" @select="selectMetric" />
      <UsageComposition :breakdown="data.totals.cost_breakdown" />
      <section class="panel gw-usage-chart-panel">
        <header class="panel-header">
          <div>
            <h2>
              {{ t('trend', { metric: metrics[view.metric].label }) }}
              <SettingHelp :label="t('trend', { metric: metrics[view.metric].label })" :text="t('trendHelp')" />
            </h2>
            <p>{{ view.split ? t('splitHint', { dimension: dimensions[view.split] }) : t('bucketHint', { bucket: bucketSummaries[data.range.bucket] }) }}</p>
          </div>
          <div class="gw-usage-controls">
            <UsageSelect :label="t('metric')" :help="t('metricHelp')" :value="view.metric" :options="metricOptions" @change="selectMetric($event as MetricKey)" />
            <UsageSelect :label="t('split')" :help="t('splitHelp')" :value="view.split" :options="[['', t('noSplit')], ...dimensionOptions(Object.keys(view.filters))]" @change="change({ split: $event as Dimension | '' })" />
          </div>
        </header>
        <UsageChart :series="data.series" :metric="view.metric" :bucket="data.range.bucket" :split="view.split" :legacy-names="view.legacyNames" @pick="pickSeries" />
      </section>
      <UsageTable :view="view" :data="data" @change="change" />
    </template>
    <section v-else-if="loading" class="panel loading-panel">{{ t('loading') }}</section>
  </div>
</template>

<style scoped>
.gw-usage-chart-panel h2 { display: flex; align-items: center; gap: 2px; }
.gw-usage-chart-panel h2 :deep(.setting-help) { margin-block: -4px; }
</style>
