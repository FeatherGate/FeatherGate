<script setup lang="ts">
import { usageText as t } from '../../i18n/messages/usage.ts'
import { calendarDate } from '../../i18n/time.ts'
import { computed, ref, useId } from 'vue'
import { formatClock, formatNumber } from '../../format.ts'
import { buckets, dimensions, filterDimensions, ranges, valueLabel } from './labels.ts'
import type { Dimension, UsageData } from './types.ts'
import SettingHelp from '../../components/SettingHelp.vue'
import UsageSelect from './UsageSelect.vue'
import { chooseRange, withFilter, type UsageView } from './view.ts'

const props = defineProps<{ view: UsageView; data: UsageData | null; loading: boolean }>()
const emit = defineEmits<{ change: [change: Partial<UsageView>] }>()

const endHelpId = useId()

const bucketOptions = computed(() => buckets.map((key): [string, string] => [
  key, key === 'auto' && props.view.bucket === key && props.data ? t('autoBucket', { bucket: t(props.data.range.bucket) }) : t(key),
]))
// Completed custom days already have a visible end date. Their exclusive
// response boundary falls on the next local date.
const showCutoff = computed(() => props.data && (
  props.view.range !== 'custom' || !props.view.to || props.view.to >= calendarDate(Date.parse(props.data.range.to))
))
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
        <span class="date-from" aria-hidden="true">{{ t('from') }}</span>
        <input type="date" :value="view.from" :aria-label="t('start')" :max="view.to || undefined" @change="setDate('from', $event)">
        <span>{{ t('to') }}</span>
        <input type="date" :value="view.to" :aria-label="t('end')" :aria-describedby="endHelpId" :min="view.from || undefined" @change="setDate('to', $event)">
        <SettingHelp :label="t('end')" :text="t('endHelp')" :description-id="endHelpId" />
      </div>
      <UsageSelect :label="t('interval')" :value="view.bucket" :options="bucketOptions" @change="emit('change', { bucket: $event as UsageView['bucket'] })" />
      <span v-if="loading" class="gw-usage-loading" role="status">{{ t('updating') }}</span>
      <span v-else-if="data && showCutoff" class="gw-usage-range-text">{{ t('asOf', { time: formatClock(data.range.to) }) }}</span>
      <div class="usage-filters-heading">
        <button type="button" class="text-button filter-expander" :aria-expanded="showFilters"
          aria-controls="usage-filter-fields" @click="expanded = !showFilters">{{ t('filters') }}</button>
        <SettingHelp v-if="showFilters" :label="t('filters')" :text="t('filtersHelp')" />
        <button v-if="active" type="button" class="text-button gw-usage-clear" @click="emit('change', { filters: {} })">{{ t('clear', { n: active }) }}</button>
      </div>
    </div>
    <div id="usage-filter-fields" :hidden="!showFilters">
      <UsageSelect
        v-for="{ dimension, current, options } in filters"
        :key="dimension"
        :label="dimensions[dimension]"
        :value="current"
        :options="options"
        :active="!!current"
        @change="setFilter(dimension, $event)"
      />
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
  padding-block: 12px 6px;
  border-top: 1px solid var(--gw-line-soft);
}
#usage-filter-fields .gw-usage-select { min-width: 0; justify-content: space-between; }
#usage-filter-fields :deep(select) { flex: 1; width: 100%; max-width: none; }
.usage-filters-heading { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 2px; font-size: 14px; }
.usage-filters-heading :deep(.setting-help) { margin-block: -4px; }
.usage-filters-heading .gw-usage-clear { margin-left: 10px; }
.gw-usage-dates { max-width: 100%; }
.gw-usage-dates input { min-width: 0; }
.date-from { display: none; }
@media (max-width: 420px) {
  .gw-usage-dates { display: grid; grid-template-columns: auto minmax(0, 1fr) auto; width: 100%; }
  .gw-usage-dates input { grid-column: 2; width: 100%; }
  .gw-usage-dates span { grid-column: 1; }
  .date-from { display: inline; }
}
@media (max-width: 1220px) {
  #usage-filter-fields:not([hidden]) { grid-template-columns: repeat(3, minmax(0, 1fr)); }
}
@media (max-width: 980px) {
  #usage-filter-fields:not([hidden]) { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
}
@media (max-width: 760px) {
  .gw-usage-toolbar-row .gw-usage-select { flex: 1 1 140px; }
  .gw-usage-range-text, .gw-usage-loading { align-self: flex-end; line-height: 30px; }
  .usage-filters-heading { flex-basis: 100%; }
  .usage-filters-heading .gw-usage-clear { margin-left: auto; }
  .gw-usage-ranges button { padding-inline: 2px; }
}
</style>
