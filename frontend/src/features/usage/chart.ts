import { computed } from 'vue'
import { language } from '../../i18n/core.ts'
import { usageText as t } from '../../i18n/messages/usage.ts'
import { displayTimeZone, repeatedTime, utcOffset } from '../../i18n/time.ts'
import type { Bucket, Dimension, UsageSeries } from './types.ts'
import { OTHER } from './labels.ts'
import { metrics, type MetricKey } from './metrics.ts'

const palette = ['#12a272', '#3e63dd', '#f79009', '#7a5af8', '#ee46bc', '#0ba5ec', '#84cc16', '#e04f16', '#15b79e', '#6172f3', '#dd2590', '#a15c07']
// Values with a meaning keep their colour whatever their rank: failures are always red.
const fixedColors: Partial<Record<Dimension, Record<string, string>>> = {
  outcome: { success: '#12a272', failure: '#f04438', running: '#3e63dd', interrupted: '#f79009' },
  cost_type: { paid: '#7a5af8', free: '#12a272', unknown: '#98a2b3', none: '#c4cad3' },
  source: { api: '#3e63dd', playground: '#f79009' },
}

export function seriesColor(value: string, index: number, split: Dimension | '', other = value === OTHER): string {
  if (other) return '#c4cad3'
  return (split && fixedColors[split]?.[value]) || palette[index % palette.length]
}

// Keep the actual minute for zones with partial-hour clock changes.
const bucketDate = computed(() => new Intl.DateTimeFormat('en-US', {
  timeZone: displayTimeZone.value,
  month: language.value === 'en' ? 'short' : '2-digit',
  day: language.value === 'en' ? 'numeric' : '2-digit',
  hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
}))

export function bucketLabel(start: string, bucket: Bucket, long = false): string {
  const parts = Object.fromEntries(bucketDate.value.formatToParts(new Date(start)).map((part) => [part.type, part.value]))
  const day = language.value === 'en' ? `${parts.month} ${parts.day}` : `${parts.month}-${parts.day}`
  if (bucket === 'hour') {
    const clock = `${parts.hour}:${parts.minute}`
    const ms = Date.parse(start)
    return [long && day, clock, repeatedTime(ms) && utcOffset(displayTimeZone.value, ms)].filter(Boolean).join(' ')
  }
  return bucket === 'week' && long ? t('weekOf', { date: day }) : day
}

// Round axis values covering [0, max], in about four steps.
export function axisTicks(max: number): number[] {
  if (!(max > 0)) return [0, 1]
  const raw = max / 4
  const magnitude = 10 ** Math.floor(Math.log10(raw))
  const step = [1, 2, 2.5, 5, 10].map((factor) => factor * magnitude).find((candidate) => candidate >= raw) ?? 10 * magnitude
  const count = Math.ceil(max / step - 1e-9)
  return Array.from({ length: count + 1 }, (_, index) => index * step)
}

// Both sides use the same rounded step. A fraction of one nano USD would
// produce duplicate money labels for the smallest savings.
function savingsTicks(low: number, high: number) {
  const step = Math.ceil(axisTicks(high - low)[1])
  const first = Math.floor(low / step)
  const last = Math.ceil(high / step)
  return Array.from({ length: last - first + 1 }, (_, index) => (first + index) * step)
}

const height = 260
const margin = { left: 72, right: 16, top: 14, bottom: 30 }

export interface ChartInput {
  series: UsageSeries
  metric: MetricKey
  bucket: Bucket
  split: Dimension | ''
  width: number
}

export function chartLayout({ series, metric: metricKey, bucket, split, width: available }: ChartInput) {
  const metric = metrics[metricKey]
  const { buckets } = series
  const width = Math.max(available, 320)
  const groups = series.groups.map((group, index) => {
    const other = group.other ?? group.value === OTHER
    return {
      key: index, value: group.value, other, color: seriesColor(group.value, index, split, other),
      values: group.points.map((point) => metric.get(point)),
    }
  })
  const totals = buckets.map((_, index) => metric.additive
    ? groups.reduce((total, group) => total + (group.values[index] ?? 0), 0)
    : Math.max(-Infinity, ...groups.map((group) => group.values[index] ?? -Infinity)))
  // A more expensive cache can make savings negative. The tooltip uses the
  // net amount, but each stack must fit even when the two sides cancel out.
  let low = 0
  let peak = Math.max(0, ...totals.filter(Number.isFinite))
  if (metricKey === 'savings') {
    totals.forEach((net, index) => {
      const negative = groups.reduce((sum, group) => sum + Math.min(0, group.values[index] ?? 0), 0)
      low = Math.min(low, negative)
      peak = Math.max(peak, net - negative)
    })
  }
  const signed = low < 0
  const ticks = signed ? savingsTicks(low, peak) : axisTicks(metric.ceiling && peak > 0 ? Math.max(peak, Math.min(metric.ceiling, peak * 1.05)) : peak)
  const tickLabels = ticks.map(value => metric.format(value))
  const left = signed ? Math.max(margin.left, ...tickLabels.map(label => 12 + 7 * label.length)) : margin.left
  const plot = { ...margin, left, width: width - left - margin.right, height: height - margin.top - margin.bottom }
  const top = ticks.at(-1)!
  const bottom = ticks[0]
  const slot = plot.width / Math.max(buckets.length, 1)
  const barWidth = Math.max(1.5, Math.min(34, slot * 0.66))
  const x = (index: number) => plot.left + slot * (index + 0.5)
  const y = (value: number) => plot.top + plot.height - ((value - bottom) / (top - bottom)) * plot.height
  const empty = !buckets.length || (!signed && peak === 0)
  const labelWidth = bucket === 'hour' ? 84 : 64
  const labelEvery = Math.max(1, Math.ceil(buckets.length / Math.max(1, Math.floor(plot.width / labelWidth))))
  const labels = buckets.flatMap(({ start }, index) => {
    if (index % labelEvery) return []
    return [{ x: Math.min(x(index), width - labelWidth / 2), text: bucketLabel(start, bucket) }]
  })

  const bars = empty || !metric.additive ? [] : buckets.flatMap((_, index) => {
    let positive = 0
    let negative = 0
    return groups.flatMap(({ color, values }) => {
      const value = values[index] ?? 0
      if (!value || (!signed && value < 0)) return []
      const start = value > 0 ? positive : negative
      const end = start + value
      if (value > 0) positive = end
      else negative = end
      const barY = y(Math.max(start, end))
      const barHeight = y(Math.min(start, end)) - barY
      return [{
        bucket: index, x: x(index) - barWidth / 2, y: barY, width: barWidth,
        height: signed ? barHeight : Math.max(0.5, barHeight), rx: groups.length === 1 ? 3 : 0, color,
      }]
    })
  })
  const lines = empty || metric.additive ? [] : groups.map(({ key, color, values }) => {
    const points = values.flatMap((value, index) => (typeof value === 'number' ? [{ bucket: index, x: x(index), y: y(value) }] : []))
    // A bucket without a value breaks the line instead of being bridged.
    const path = points.map((point, index) => `${index && points[index - 1].bucket === point.bucket - 1 ? 'L' : 'M'}${point.x.toFixed(1)},${point.y.toFixed(1)}`).join('')
    return { key, color, path, dots: buckets.length <= 62 ? points : [] }
  })

  return {
    width, height, plot, empty, groups, totals, bars, lines, x, signed,
    ticks: ticks.map((value, index) => ({ value, y: y(value), label: tickLabels[index] })),
    labels,
    slots: buckets.map((_, index) => ({ x: plot.left + slot * index, width: slot })),
  }
}
