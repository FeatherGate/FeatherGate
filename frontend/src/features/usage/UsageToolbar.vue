<script setup lang="ts">
import { usageText as t } from '../../i18n/messages/usage.ts'
import { displayTimeZone, formatBound } from '../../i18n/time.ts'
import { computed, ref } from 'vue'
import { formatNumber } from '../../format.ts'
import { buckets, dimensions, filterDimensions, ranges, valueLabel } from './labels.ts'
import type { Dimension, UsageData } from './types.ts'
import SettingHelp from '../../components/SettingHelp.vue'
import UsageSelect from './UsageSelect.vue'
import { chooseRange, withFilter, type UsageView } from './view.ts'

const props = defineProps<{ view: UsageView; data: UsageData | null; loading: boolean }>()
const emit = defineEmits<{ change: [change: Partial<UsageView>] }>()

const help = {
  key: 'keyHelp', model: 'modelHelp', route: 'routeHelp', provider: 'providerHelp', source: 'sourceHelp',
  cost_type: 'billingHelp', outcome: 'outcomeHelp', failure_kind: 'failureHelp', effort: 'effortHelp',
  endpoint: 'endpointHelp', delivery: 'deliveryHelp', stream_outcome: 'streamHelp',
} as const

const bucketOptions = computed(() => buckets.map((key): [string, string] => [key, t(key)]))
const active = computed(() => Object.keys(props.view.filters).length)
const expanded = ref<boolean>()
// A shared or drilled-down view should reveal what is being filtered.
const showFilters = computed(() => expanded.value ?? active.value > 0)
const filters = computed(() => filterDimensions.map((dimension) => {
  const current = props.view.filters[dimension] ?? ''
  const options = (props.data?.options?.[dimension] ?? []).map(({ value, requests }): [string, string] => [value, `${valueLabel(dimension, value, !props.view.legacyNames)} · ${formatNumber(requests)}`])
  // A bookmarked value may have no requests in this range; keep it visible and removable.
  if (current && !options.some(([value]) => value === current)) options.unshift([current, `${valueLabel(dimension, current, !props.view.legacyNames)} · 0`])
  return { dimension, current, options: [['', t('all')], ...options] as Array<[string, string]> }
}))

function setFilter(dimension: Dimension, value: string) {
  expanded.value = true
  emit('change', { filters: withFilter(props.view.filters, dimension, value) })
}

function setDate(name: 'from' | 'to', event: Event) {
  emit('change', { [name]: (event.target as HTMLInputElement).value })
}
</script>

<template>
  <section class="panel gw-usage-toolbar">
    <div class="gw-usage-toolbar-row">
      <div class="gw-usage-ranges" role="group" :aria-label="t('range')">
        <button
          v-for="value in ranges"
          :key="value"
          type="button"
          :class="{ 'is-active': view.range === value }"
          :aria-pressed="view.range === value"
          @click="emit('change', chooseRange(view, value))"
        >{{ t(value) }}</button>
      </div>
      <div v-if="view.range === 'custom'" class="gw-usage-dates">
        <input type="date" :value="view.from" :aria-label="t('start')" :max="view.to || undefined" @change="setDate('from', $event)">
        <span>{{ t('to') }}</span>
        <input type="date" :value="view.to" :aria-label="t('end')" :min="view.from || undefined" @change="setDate('to', $event)">
      </div>
      <UsageSelect :label="t('interval')" :help="t('intervalHelp')" :value="view.bucket" :options="bucketOptions" @change="emit('change', { bucket: $event as UsageView['bucket'] })" />
      <span v-if="data" class="gw-usage-range-text">{{ t('bounds', { from: formatBound(data.range.from), to: formatBound(data.range.to), zone: displayTimeZone }) }}</span>
      <span v-if="loading" class="gw-usage-loading" role="status">{{ t('updating') }}</span>
    </div>
    <div class="gw-usage-filters">
      <div class="usage-filters-heading">
        <button type="button" class="text-button filter-expander" :aria-expanded="showFilters"
          aria-controls="usage-filter-fields" @click="expanded = !showFilters">{{ t('filters') }}</button>
        <SettingHelp :label="t('filters')" :text="t('filtersHelp')" />
        <button v-if="active" type="button" class="text-button gw-usage-clear" @click="emit('change', { filters: {} })">{{ t('clear', { n: active }) }}</button>
      </div>
      <div id="usage-filter-fields" :hidden="!showFilters">
        <UsageSelect
          v-for="{ dimension, current, options } in filters"
          :key="dimension"
          :label="dimensions[dimension]"
          :help="t(help[dimension])"
          :value="current"
          :options="options"
          :active="!!current"
          @change="setFilter(dimension, $event)"
        />
      </div>
    </div>
  </section>
</template>

<style scoped>
#usage-filter-fields:not([hidden]) {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  width: 100%;
  align-items: end;
  gap: 12px 18px;
  padding-bottom: 6px;
}
#usage-filter-fields .gw-usage-select { min-width: 0; justify-content: space-between; }
#usage-filter-fields :deep(select) { flex: 1; width: 100%; max-width: none; }
.usage-filters-heading { display: flex; align-items: center; flex-basis: 100%; gap: 2px; font-size: 14px; }
.usage-filters-heading :deep(.setting-help) { margin-block: -4px; }
.usage-filters-heading .gw-usage-clear { margin-left: auto; }
.gw-usage-range-text { overflow-wrap: anywhere; }
.gw-usage-dates { max-width: 100%; }
.gw-usage-dates input { min-width: 0; }
@media (max-width: 1220px) {
  #usage-filter-fields:not([hidden]) { grid-template-columns: repeat(3, minmax(0, 1fr)); }
}
@media (max-width: 980px) {
  #usage-filter-fields:not([hidden]) { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
}
@media (max-width: 760px) {
  .gw-usage-toolbar-row .gw-usage-select { flex: 1 1 100%; }
  .gw-usage-filters { align-items: stretch; row-gap: 12px; }
  .gw-usage-ranges button { padding-inline: 2px; }
}
</style>
