<script setup lang="ts">
import { usageText as t } from '../../i18n/messages/usage.ts'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { bucketLabel, chartLayout } from './chart.ts'
import { seriesLabel } from './labels.ts'
import { metrics, type MetricKey } from './metrics.ts'
import type { Bucket, Dimension, UsageSeries } from './types.ts'

const props = defineProps<{ series: UsageSeries; metric: MetricKey; bucket: Bucket; split: Dimension | ''; legacyNames: boolean }>()
const emit = defineEmits<{ pick: [value: string] }>()

const root = ref<HTMLElement | null>(null)
const width = ref(0)
const hover = ref(-1)
let observer: ResizeObserver | undefined

const metric = computed(() => metrics[props.metric])
const chart = computed(() => chartLayout({ ...props, width: width.value }))
const hovered = computed(() => hover.value >= 0 && !chart.value.empty)

const tooltip = computed(() => {
  const { groups, totals, width: chartWidth, x } = chart.value
  const index = hover.value
  const start = props.series.buckets[index]?.start
  if (!hovered.value || !start) return null
  const position = x(index)
  return {
    // Beside the cursor, on the side with room.
    left: position > chartWidth - 250 ? position - 232 : Math.min(Math.max(position + 12, 8), chartWidth - 230),
    title: bucketLabel(start, props.bucket, true),
    entries: groups
      .flatMap(({ key, color, values }) => {
        const value = values[index]
        return typeof value === 'number' && (value !== 0 || groups.length === 1) ? [{ key, color, value }] : []
      })
      .sort((a, b) => b.value - a.value)
      .slice(0, 8)
      .map(({ key, color, value }) => ({ key, color, label: groups.length === 1 ? metric.value.label : seriesLabel(props.split, groups[key].value, groups[key].other, !props.legacyNames), text: metric.value.format(value) })),
    total: metric.value.additive && groups.length > 1 ? metric.value.format(totals[index]) : null,
  }
})

const legend = computed(() => (chart.value.groups.length < 2 ? [] : chart.value.groups.map(({ key, value, other, color, values }) => ({
  key, value, other, color,
  label: other && !metric.value.additive
    ? t('outsideTop', { count: chart.value.groups.length - 1 })
    : seriesLabel(props.split, value, other, !props.legacyNames),
  total: metric.value.additive ? metric.value.format(values.reduce<number>((sum, item) => sum + (item ?? 0), 0)) : null,
}))))

onMounted(() => {
  observer = new ResizeObserver(([entry]) => { width.value = Math.floor(entry.contentRect.width) })
  observer.observe(root.value!)
})
onBeforeUnmount(() => observer?.disconnect())
</script>

<template>
  <div ref="root" class="gw-usage-chart" :class="{ 'signed-savings': chart.signed }" @mouseleave="hover = -1">
    <p v-if="chart.empty" class="gw-usage-chart-empty">{{ t('chartEmpty') }}</p>
    <svg :width="chart.width" :height="chart.height" :viewBox="`0 0 ${chart.width} ${chart.height}`" role="img" :aria-label="t('trend', { metric: metric.label })">
      <template v-for="tick in chart.ticks" :key="tick.value">
        <line :x1="chart.plot.left" :x2="chart.width - chart.plot.right" :y1="tick.y" :y2="tick.y" :class="tick.value ? 'gw-usage-grid' : 'gw-usage-axis'" />
        <text :x="chart.plot.left - 8" :y="tick.y + 4" class="gw-usage-tick" text-anchor="end">{{ tick.label }}</text>
      </template>
      <text v-for="label in chart.labels" :key="label.x" :x="label.x" :y="chart.height - 10" class="gw-usage-tick" text-anchor="middle">{{ label.text }}</text>
      <rect
        v-for="(bar, index) in chart.bars"
        :key="index"
        :x="bar.x"
        :y="bar.y"
        :width="bar.width"
        :height="bar.height"
        :rx="bar.rx"
        :fill="bar.color"
        :opacity="hover === -1 || hover === bar.bucket ? 1 : 0.55"
      />
      <template v-for="line in chart.lines" :key="line.key">
        <path :d="line.path" fill="none" :stroke="line.color" stroke-width="2" stroke-linejoin="round" />
        <circle v-for="dot in line.dots" :key="dot.bucket" :cx="dot.x" :cy="dot.y" :r="hover === dot.bucket ? 4 : 2.5" :fill="line.color" />
      </template>
      <line v-if="hovered" :x1="chart.x(hover)" :x2="chart.x(hover)" :y1="chart.plot.top" :y2="chart.plot.top + chart.plot.height" class="gw-usage-cursor" />
      <rect
        v-for="(slot, index) in chart.slots"
        :key="index"
        :x="slot.x"
        :y="chart.plot.top"
        :width="slot.width"
        :height="chart.plot.height"
        fill="transparent"
        @mouseenter="hover = index"
      />
    </svg>
    <div v-if="tooltip" class="gw-usage-tooltip" :style="{ left: `clamp(0px, ${tooltip.left}px, 100% - 220px)` }">
      <strong>{{ tooltip.title }}</strong>
      <div v-for="entry in tooltip.entries" :key="entry.key" class="gw-usage-tooltip-row">
        <i :style="{ background: entry.color }" /><span>{{ entry.label }}</span><b>{{ entry.text }}</b>
      </div>
      <div v-if="tooltip.total !== null" class="gw-usage-tooltip-row is-total"><span>{{ t('total') }}</span><b>{{ tooltip.total }}</b></div>
    </div>
    <div v-if="legend.length" class="gw-usage-legend">
      <component
        :is="item.other ? 'span' : 'button'"
        v-for="item in legend"
        :key="item.key"
        class="gw-usage-legend-item"
        v-bind="item.other ? {} : { type: 'button', title: t('isolate', { label: item.label }), onClick: () => emit('pick', item.value) }"
      >
        <i :style="{ background: item.color }" /><span>{{ item.label }}</span><b v-if="item.total !== null">{{ item.total }}</b>
      </component>
    </div>
  </div>
</template>

<style scoped>
.signed-savings .gw-usage-axis { stroke: var(--gw-ink-3); stroke-width: 1.5; }
.signed-savings .gw-usage-tick { fill: var(--gw-ink-2); }
</style>
