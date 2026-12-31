import { requestsText as t } from '../../i18n/messages/requests.ts'
import { computed } from 'vue'
import { localizedError } from '../../i18n/core.ts'
import { zoneName } from '../../i18n/zoneNames.ts'
import { wallInstant, wallTime } from '../../i18n/time.ts'
import { valueLabel } from '../usage/labels.ts'
import { reservedName } from '../usage/names.ts'

export const emptyFilters = {
  from: '', to: '', fromInvalidZone: '', toInvalidZone: '', end_exclusive: '', source: '', key_id: '', group_id: '', route_id: '', provider_id: '', status: '', fallback: '', http_status: '', endpoint: '', model: '',
  key_name: '', route_alias: '', provider_name: '', distinct_names: '', cost_type: '', effort: '', delivery: '', stream_outcome: '', failure_kind: '',
}
export type RequestFilters = typeof emptyFilters
export type FilterName = keyof RequestFilters
export type FilterOptions = Record<'keys' | 'groups' | 'routes' | 'providers', Array<{ id: number; name: string }>>

export const outcomes = ['success', 'failure', 'running', 'interrupted']
export const results = computed((): Array<[string, string]> => [
  ['', t('all')], ...outcomes.map((value): [string, string] => [value, valueLabel('outcome', value)]),
  ['complete', t('complete')], ['failed', t('failed')],
])

export const endpoints = computed((): Array<[string, string]> => [
  ['', t('allEndpoints')], ['/v1/chat/completions', 'Chat Completions'], ['/v1/responses', `Responses · ${t('create')}`],
  ['/v1/responses/{response_id}', `Responses · ${t('readDelete')}`], ['/v1/responses/{response_id}/cancel', `Responses · ${t('cancel')}`],
  ['/v1/responses/{response_id}/input_items', `Responses · ${t('inputItems')}`], ['/v1/responses/compact', `Responses · ${t('compact')}`],
  ['/v1/responses/input_tokens', `Responses · ${t('count')}`], ['/v1/conversations', `Conversations · ${t('create')}`],
  ['/v1/conversations/{conversation_id}', `Conversations · ${t('conversation')}`], ['/v1/conversations/{conversation_id}/items', `Conversations · ${t('list')}`],
  ['/v1/conversations/{conversation_id}/items/{item_id}', `Conversations · ${t('item')}`], ['unknown', valueLabel('endpoint', 'unknown')],
])

// Only carry known filters. In particular, never copy content searches or request bodies into a link.
const directFilters = [
  'source', 'endpoint', 'model', 'key_id', 'group_id', 'route_id', 'provider_id', 'fallback', 'http_status',
  'key_name', 'provider_name', 'route_alias', 'cost_type', 'effort', 'delivery', 'stream_outcome', 'failure_kind',
] as const
const idFilters = ['key_id', 'group_id', 'route_id', 'provider_id'] as const

export function requestQuery(filters: RequestFilters, page: number, pageSize: number): URLSearchParams {
  if (filters.http_status && !/^[1-5]\d\d$/.test(filters.http_status)) throw localizedError(() => t('invalidHttp'))
  for (const name of idFilters) {
    const id = filters[name]
    if (id && (!/^[1-9]\d{0,18}$/.test(id) || BigInt(id) > 9223372036854775807n)) throw localizedError(() => t('invalidId', { name }))
  }
  const query = new URLSearchParams({ limit: String(pageSize), offset: String((page - 1) * pageSize) })
  for (const name of directFilters) if (filters[name]) query.set(name, filters[name])
  if (filters.distinct_names && (reservedName(filters.route_alias) || reservedName(filters.provider_name))) query.set('distinct_names', 'true')
  if (outcomes.includes(filters.status)) query.set('outcome', filters.status)
  else if (filters.status) query.set('success', String(filters.status === 'complete'))
  for (const name of ['from', 'to'] as const) {
    const originalZone = filters[name === 'from' ? 'fromInvalidZone' : 'toInvalidZone']
    if (originalZone) throw localizedError(() => t('reenterTime', { zone: zoneName(originalZone) }))
    if (filters[name]) query.set(name, requestTime(filters[name]))
  }
  if (filters.to && filters.end_exclusive) query.set('end_exclusive', 'true')
  return query
}

// Linked bounds stay in their original RFC3339 representation until the user edits that field.
const local = /^\d{4,}-\d\d-\d\dT\d\d:\d\d(?::\d\d(?:\.\d{1,3})?)?$/

export function inputTime(value: string): string {
  return local.test(value) ? value : wallTime(value)
}

function requestTime(value: string): string {
  // Date.parse rolls dates such as February 30 into March. Check the written
  // date before applying any offset, including in hand-edited links.
  const minute = value.slice(0, 16)
  if (!inputTime(value) || new Date(minute + 'Z').toISOString().slice(0, 16) !== minute) throw new RangeError('Invalid time value')
  return local.test(value) ? wallInstant(value) : value
}

// Applied filters already contain instants. Freeze the times of pending edits
// in the old zone before the inputs are redrawn in a different one.
export function preserveDraftTimes(filters: RequestFilters, oldZone: string) {
  for (const name of ['from', 'to'] as const) {
    const value = filters[name]
    const marker = name === 'from' ? 'fromInvalidZone' : 'toInvalidZone'
    if (!local.test(value) || filters[marker]) continue
    try {
      filters[name] = wallInstant(value, oldZone)
    } catch {
      // Preserve the draft. Reinterpreting a skipped/repeated hour in a new
      // zone could silently submit a completely different range.
      filters[marker] = oldZone
    }
  }
}

// Filters carried by a usage link, see requestsHref in features/usage/view.ts.
export function filtersFromHash(hash: string): RequestFilters {
  const params = new URLSearchParams(hash.slice(hash.indexOf('?') + 1))
  const filters = { ...emptyFilters }
  for (const name of directFilters) filters[name] = params.get(name) ?? ''
  if (params.get('distinct_names') === 'true' && (reservedName(filters.route_alias) || reservedName(filters.provider_name))) filters.distinct_names = 'true'
  filters.http_status = filters.http_status.trim()
  for (const name of idFilters) filters[name] = filters[name].trim().replace(/^0+(?=\d)/, '')
  // URLSearchParams decodes a literal '+' as a space in a hand-written offset.
  for (const name of ['from', 'to'] as const) filters[name] = (params.get(name) ?? '').replace(/ (\d\d:\d\d)$/, '+$1')
  // Offset-free legacy links were parsed at fixed UTC+8, even on a
  // browser with a different local zone. Keep malformed input for validation.
  for (const name of ['from', 'to'] as const) {
    const value = filters[name]
    if (!local.test(value)) continue
    const ms = Date.parse(value + '+08:00')
    if (Number.isFinite(ms) && new Date(ms + 8 * 3_600_000).toISOString().slice(0, 16) === value.slice(0, 16)) {
      filters[name] = new Date(ms).toISOString()
    }
  }
  if (filters.to && params.get('end_exclusive') === 'true') filters.end_exclusive = 'true'
  const outcome = params.get('outcome') ?? ''
  if (outcomes.includes(outcome)) filters.status = outcome
  else if (params.get('success') === 'false' || params.get('status') === 'failed') filters.status = 'failed'
  else if (params.get('success') === 'true' || params.get('status') === 'success') filters.status = 'complete'
  return filters
}

export function requestHash(query: URLSearchParams): string {
  const params = new URLSearchParams(query)
  params.delete('limit')
  params.delete('offset')
  return params.size ? `#/requests?${params}` : '#/requests'
}
