<script setup lang="ts">
import { usageText as t } from '../../i18n/messages/usage.ts'
import { displayTimeZone, formatBound } from '../../i18n/time.ts'
import { computed } from 'vue'
import { formatNumber } from '../../format.ts'
import { buckets, dimensions, filterDimensions, ranges, valueLabel } from './labels.ts'
import type { Dimension, UsageData } from './types.ts'
import UsageSelect from './UsageSelect.vue'
import { chooseRange, withFilter, type UsageView } from './view.ts'

const props = defineProps<{ view: UsageView; data: UsageData | null; loading: boolean }>()
const emit = defineEmits<{ change: [change: Partial<UsageView>] }>()

const bucketOptions = computed(() => buckets.map((key): [string, string] => [key, t(key)]))
const active = computed(() => Object.keys(props.view.filters).length)
const filters = computed(() => filterDimensions.map((dimension) => {
  const current = props.view.filters[dimension] ?? ''
  const options = (props.data?.options?.[dimension] ?? []).map(({ value, requests }): [string, string] => [value, `${valueLabel(dimension, value, !props.view.legacyNames)} · ${formatNumber(requests)}`])
  // A bookmarked value may have no requests in this range; keep it visible and removable.
  if (current && !options.some(([value]) => value === current)) options.unshift([current, `${valueLabel(dimension, current, !props.view.legacyNames)} · 0`])
  return { dimension, current, options: [['', t('all')], ...options] as Array<[string, string]> }
}))

function setFilter(dimension: Dimension, value: string) {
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
      <UsageSelect :label="t('interval')" :value="view.bucket" :options="bucketOptions" @change="emit('change', { bucket: $event as UsageView['bucket'] })" />
      <span v-if="data" class="gw-usage-range-text">{{ t('bounds', { from: formatBound(data.range.from), to: formatBound(data.range.to), zone: displayTimeZone }) }}</span>
      <span v-if="loading" class="gw-usage-loading" role="status">{{ t('updating') }}</span>
    </div>
    <div class="gw-usage-filters">
      <UsageSelect
        v-for="{ dimension, current, options } in filters"
        :key="dimension"
        :label="dimensions[dimension]"
        :value="current"
        :options="options"
        :active="!!current"
        @change="setFilter(dimension, $event)"
      />
      <button v-if="active" type="button" class="text-button gw-usage-clear" @click="emit('change', { filters: {} })">{{ t('clear', { n: active }) }}</button>
    </div>
  </section>
</template>

<style scoped>
.gw-usage-range-text { overflow-wrap: anywhere; }
.gw-usage-dates { max-width: 100%; }
.gw-usage-dates input { min-width: 0; }
@media (max-width: 760px) {
  .gw-usage-filters:lang(en) .gw-usage-select { flex-basis: 220px; }
}
</style>
