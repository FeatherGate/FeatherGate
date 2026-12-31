import { usageText as t } from '../../i18n/messages/usage.ts'
// What the page shows. The whole view lives in the URL hash, so any view can be bookmarked.
import type { Bucket, Dimension, Filters, RangeKey, UsageData, UsageRow } from './types.ts'
import { localizedError } from '../../i18n/core.ts'
import { addCalendarDays, calendarDate, dayStart, displayTimeZone } from '../../i18n/time.ts'
import { reservedName, upgradeLegacyNames } from './names.ts'
import { buckets, dimensions, ranges } from './labels.ts'
import { metrics, type MetricKey } from './metrics.ts'

export interface UsageView {
  range: RangeKey
  from: string
  to: string
  bucket: Bucket | 'auto'
  metric: MetricKey
  split: Dimension | ''
  group: Dimension
  group2: Dimension | ''
  sort: string
  desc: boolean
  filters: Filters
  legacyNames: boolean
}

const defaults: Omit<UsageView, 'filters' | 'legacyNames'> = {
  range: '30d', from: '', to: '', bucket: 'auto', metric: 'cost', split: '', group: 'route', group2: '', sort: '', desc: true,
}

// [from, to) in epoch milliseconds. Only the rolling window has a fixed duration.
export function viewRange(view: Pick<UsageView, 'range' | 'from' | 'to'>, now = Date.now()): [number, number] {
  if (view.range === '24h') return [now - 86_400_000, now]
  if (view.range === 'all') return [dayStart('2020-01-01'), now]
  const today = calendarDate(now)
  if (view.range === 'custom') {
    const from = dayStart(view.from || today)
    const last = view.to || today
    const lastStart = dayStart(last)
    if (!Number.isFinite(from) || !Number.isFinite(lastStart) || from > now || lastStart < from) {
      throw localizedError(() => t('invalidDates'))
    }
    if (last >= today) return [from, Math.max(now, from + 1)]
    // A date-line change can skip an entire day immediately after a valid end date.
    const next = dayStart(addCalendarDays(last, 1))
    return [from, Number.isFinite(next) ? next : dayStart(addCalendarDays(last, 2))]
  }
  const daysBack = { today: 0, '7d': 6, '30d': 29, '90d': 89 }[view.range]
  const from = dayStart(addCalendarDays(today, -daysBack))
  return [from, Math.max(now, from + 1)]
}

export function readView(hash: string): UsageView {
  const params = new URLSearchParams(hash.split('?')[1] ?? '')
  const text = (name: keyof typeof defaults) => params.get(name) ?? String(defaults[name])
  const known = <T extends string>(value: string, allowed: string[], fallback: T) => (allowed.includes(value) ? value as T : fallback)
  const names = Object.keys(dimensions)
  const group = known<Dimension>(text('group'), names, defaults.group)
  const group2 = known<Dimension | ''>(text('group2'), names, '')
  const filters: Filters = {}
  for (const name of names as Dimension[]) {
    const value = params.get(`f.${name}`)
    if (value) filters[name] = value
  }
  return {
    range: known<RangeKey>(text('range'), ranges, defaults.range),
    from: text('from'),
    to: text('to'),
    bucket: known<UsageView['bucket']>(text('bucket'), buckets, 'auto'),
    metric: known<MetricKey>(text('metric'), Object.keys(metrics), defaults.metric),
    split: known<Dimension | ''>(text('split'), names, ''),
    group,
    group2: group2 === group ? '' : group2,
    sort: text('sort'),
    desc: params.get('desc') !== '0',
    ...(params.get('distinct_names') === 'true' ? { filters, legacyNames: false } : upgradeLegacyNames(filters)),
  }
}

export function viewHash(view: UsageView): string {
  const params = new URLSearchParams()
  for (const name of Object.keys(defaults) as Array<keyof typeof defaults>) {
    if ((name === 'from' || name === 'to') && view.range !== 'custom') continue
    if (view[name] !== defaults[name]) params.set(name, name === 'desc' ? '0' : String(view[name]))
  }
  for (const [name, value] of Object.entries(view.filters)) params.set(`f.${name}`, value)
  if (!view.legacyNames && (reservedName(view.filters.route) || reservedName(view.filters.provider))) params.set('distinct_names', 'true')
  const query = params.toString()
  return `#/usage${query ? `?${query}` : ''}`
}

export function usageQuery(view: UsageView, now = Date.now()): URLSearchParams {
  const [from, to] = viewRange(view, now)
  const params = new URLSearchParams({
    timezone: displayTimeZone.value,
    from: new Date(from).toISOString(), to: new Date(to).toISOString(), end_exclusive: 'true', bucket: view.bucket, group: view.group, metric: view.metric,
  })
  if (view.range === 'all') params.set('all_time', 'true')
  if (!view.legacyNames) params.set('distinct_names', 'true')
  if (view.group2) params.set('group2', view.group2)
  if (view.split) params.set('split', view.split)
  for (const [name, value] of Object.entries(view.filters)) params.set(name, value)
  return params
}

export function withFilter(filters: Filters, dimension: Dimension, value: string): Filters {
  const next = { ...filters }
  if (value) next[dimension] = value
  else delete next[dimension]
  return next
}

// Switching to custom dates starts from the range on screen.
export function chooseRange(view: UsageView, range: RangeKey, now = Date.now()): Partial<UsageView> {
  if (range !== 'custom' || view.range === 'custom') return { range }
  const [from, to] = viewRange(view, now)
  return { range, from: calendarDate(from), to: calendarDate(to) }
}

function rowFilters(view: UsageView, row: UsageRow): Filters {
  const filters: Filters = { [view.group]: row.group }
  if (view.group2) filters[view.group2] = row.group2
  return filters
}

// Drilling into a row filters by it and regroups by the most useful dimension still free.
export function drillInto(view: UsageView, row: UsageRow): Partial<UsageView> {
  const filters = { ...view.filters, ...rowFilters(view, row) }
  const free = (['key', 'model', 'route', 'provider', 'source', 'outcome'] as Dimension[]).find((dimension) => !filters[dimension])
  return { filters, group: free ?? view.group, group2: '', split: view.split && filters[view.split] ? '' : view.split }
}

// Use the response window and the names recorded at request time. A current
// database ID can refer to several names, or no longer exist at all.
export function requestsHref(view: UsageView, range: UsageData['range'], row: UsageRow): string {
  const params = new URLSearchParams({ from: range.from, to: range.to, end_exclusive: 'true' })
  const names: Partial<Record<Dimension, string>> = { key: 'key_name', route: 'route_alias', provider: 'provider_name' }
  const filters = { ...view.filters, ...rowFilters(view, row) }
  for (const dimension of Object.keys(dimensions) as Dimension[]) {
    const value = filters[dimension]
    if (value) params.set(names[dimension] ?? dimension, value)
  }
  if (!view.legacyNames && (reservedName(filters.route) || reservedName(filters.provider))) params.set('distinct_names', 'true')
  return `#/requests?${params}`
}
