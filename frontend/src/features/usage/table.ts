import { usageText as t } from '../../i18n/messages/usage.ts'
import type { Dimension, UsageRow } from './types.ts'
import { exactUSD, formatCompact, formatDuration, formatMoney, formatNumber, formatRatio } from '../../format.ts'
import { dimensions, valueLabel } from './labels.ts'
import { describeChange, metrics, relativeChange, share, type Change, type MetricKey } from './metrics.ts'
import type { UsageView } from './view.ts'

export interface Cell {
  text: string
  title?: string
  note?: string | false
  muted?: boolean
  change?: Change
}

export interface Column {
  key: string
  label: string
  title?: string
  value: (row: UsageRow) => number
  cell: (row: UsageRow) => Cell
}

const range = (low: number | null, high: number | null) => `${formatDuration(low)} / ${formatDuration(high)}`

function timingColumn(kind: 'first_event' | 'first_text', label: string, title: string): Column {
  return {
    key: `${kind}_p95`, label, title,
    value: (row) => row[`${kind}_p95_ms`] ?? -1,
    cell: (row) => {
      const samples = row[`${kind}_samples`]
      return samples ? { text: range(row[`${kind}_p50_ms`], row[`${kind}_p95_ms`]), note: t('samples', { n: formatNumber(samples) }) } : { text: '—' }
    },
  }
}

export function usageColumns(metricKey: MetricKey, group: Dimension): Column[] {
  const metric = metrics[metricKey]
  const change = (row: UsageRow) => relativeChange(metric.get(row), row.previous ? metric.get(row.previous) : null)
  // Stream timing is recorded per endpoint, so it means something only for transport dimensions.
  const timing = ['endpoint', 'delivery', 'stream_outcome'].includes(group) ? [
    timingColumn('first_event', t('event', { quantile: 'p50 / p95' }), t('eventHint')),
    timingColumn('first_text', t('text', { quantile: 'p50 / p95' }), t('textHint')),
  ] : []
  return [
    {
      key: 'requests', label: t('requests'), value: (row) => row.requests,
      cell: (row) => ({ text: formatNumber(row.requests), note: (row.failures > 0 || row.running > 0) && t('rate', { rate: formatRatio(row.success_rate) }) }),
    },
    {
      key: 'tokens', label: t('tokens'), value: (row) => row.total_tokens,
      cell: (row) => ({
        text: `${formatCompact(row.input_tokens)} / ${formatCompact(row.output_tokens)}`,
        note: row.cached_input_tokens > 0 && t('cacheHitRate', { rate: formatRatio(share(row.cached_input_tokens, row.input_tokens)) }),
      }),
    },
    {
      key: 'cost', label: t('cost'), value: (row) => row.cost_nano ?? -1,
      cell: (row) => ({
        text: formatMoney(row.cost_nano), title: row.cost_nano == null ? '' : `$${exactUSD(row.cost_nano)}`,
        note: row.unpriced_successes > 0 && t('unpricedCount', { n: formatNumber(row.unpriced_successes) }),
      }),
    },
    { key: 'savings', label: t('cacheSavings'), value: (row) => row.savings_nano ?? -1, cell: (row) => ({ text: row.savings_nano ? formatMoney(row.savings_nano) : '—' }) },
    {
      key: 'duration_p95', label: t('latency', { quantile: 'p50 / p95' }), value: (row) => row.duration_p95_ms ?? -1,
      cell: (row) => ({ text: range(row.duration_p50_ms, row.duration_p95_ms), note: typeof row.ttft_p50_ms === 'number' && `TTFT p50 ${formatDuration(row.ttft_p50_ms)}` }),
    },
    ...timing,
    {
      key: 'change', label: t('change'), title: t('changeHint', { metric: metric.label }), value: (row) => change(row) ?? -Infinity,
      cell: (row) => {
        const described = describeChange(change(row))
        return described
          ? { text: described.text, change: described, title: t('previous', { value: row.previous ? metric.format(metric.get(row.previous)) : t('missing') }) }
          : { text: row.previous ? '—' : t('new'), muted: true }
      },
    },
  ]
}

// Without a chosen column, rows follow the metric in the chart, largest first.
export function sortRows(rows: UsageRow[], view: UsageView, columns: Column[]): UsageRow[] {
  const column = columns.find(({ key }) => key === view.sort)
  const value = column?.value ?? ((row: UsageRow) => metrics[view.metric].get(row) ?? -Infinity)
  const direction = column && !view.desc ? -1 : 1
  return [...rows].sort((a, b) => {
    const [left, right] = [value(a), value(b)]
    return left === right ? 0 : direction * (right - left)
  })
}

const csvColumns = (): Array<[string, (row: UsageRow) => string | number | null | undefined]> => [
  [t('requests'), (row) => row.requests], [t('success'), (row) => row.successes], [t('failure'), (row) => row.failures], [t('running'), (row) => row.running],
  [t('successRate'), (row) => row.success_rate?.toFixed(4)],
  [t('csvInput'), (row) => row.input_tokens], [t('csvCached'), (row) => row.cached_input_tokens], [t('csvWrite'), (row) => row.cache_write_tokens],
  [t('csvOutput'), (row) => row.output_tokens], [t('csvReasoning'), (row) => row.reasoning_tokens],
  [t('csvCost'), (row) => exactUSD(row.cost_nano)], [t('csvUnpriced'), (row) => row.unpriced_successes], [t('csvSavings'), (row) => exactUSD(row.savings_nano)],
  [t('latency', { quantile: 'p50 ms' }), (row) => row.duration_p50_ms], [t('latency', { quantile: 'p95 ms' }), (row) => row.duration_p95_ms], [t('latency', { quantile: 'p99 ms' }), (row) => row.duration_p99_ms],
  ['TTFT p50 ms', (row) => row.ttft_p50_ms], ['TTFT p95 ms', (row) => row.ttft_p95_ms], ['TTFT p99 ms', (row) => row.ttft_p99_ms],
  [t('event', { quantile: 'p50 ms' }), (row) => row.first_event_p50_ms], [t('event', { quantile: 'p95 ms' }), (row) => row.first_event_p95_ms],
  [t('text', { quantile: 'p50 ms' }), (row) => row.first_text_p50_ms], [t('text', { quantile: 'p95 ms' }), (row) => row.first_text_p95_ms],
]

export function usageCSV(view: Pick<UsageView, 'group' | 'group2' | 'legacyNames'>, rows: UsageRow[]): string {
  const { group, group2 } = view
  // Dimension labels can contain untrusted names. Keep formula-like values
  // as text in a spreadsheet without touching the numeric metric columns.
  const text = (dimension: Dimension, value: string) => {
    const label = valueLabel(dimension, value, !view.legacyNames)
    return /^(?:['\t\r\n]|\s*[=+@＝＋－＠-])/.test(label) ? "'" + label : label
  }
  const names: Array<[string, (row: UsageRow) => string]> = [[dimensions[group], (row) => text(group, row.group)]]
  if (group2) names.push([dimensions[group2], (row) => text(group2, row.group2 ?? '')])
  const columns = [...names, ...csvColumns()]
  const escape = (value: string) => (/[",\r\n]/.test(value) ? `"${value.replaceAll('"', '""')}"` : value)
  const lines = [columns.map(([header]) => header), ...rows.map((row) => columns.map(([, read]) => String(read(row) ?? '')))]
  // The byte order mark makes Excel read the file as UTF-8.
  return `\ufeff${lines.map((line) => line.map(escape).join(',')).join('\r\n')}\r\n`
}
