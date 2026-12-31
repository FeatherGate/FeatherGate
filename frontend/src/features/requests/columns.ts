import { language } from '../../i18n/core.ts'
import { logText as l } from '../../i18n/messages/requestFilters.ts'
import { requestsText as t } from '../../i18n/messages/requests.ts'

export type FieldGroup = 'basic' | 'performance' | 'usage' | 'diagnostics'

// Both settings surfaces share the same order, labels and defaults.
// Keep IDs independent of translated labels and physical column positions.
function field<const Id extends string>(id: Id, group: FieldGroup, label: () => string, defaultOn = false) {
  return { id, group, label, defaultOn }
}

export const fields = [
  field('time', 'basic', () => t('time'), true),
  field('keyModel', 'basic', () => t('keyModel'), true),
  field('route', 'basic', () => t('routeProvider'), true),
  field('result', 'basic', () => t('result'), true),
  field('endpoint', 'basic', () => t('endpoint')),
  field('source', 'basic', () => t('source')),
  field('duration', 'performance', () => t('totalTime'), true),
  field('ttft', 'performance', () => t('ttftColumn'), true),
  field('firstText', 'performance', () => t('firstText')),
  field('tps', 'performance', () => t('tpsColumn')),
  field('tokens', 'usage', () => t('tokens'), true),
  field('cache', 'usage', () => t('cacheRate'), true),
  field('cost', 'usage', () => t('cost'), true),
  field('reasoningTokens', 'usage', () => t('reasoningTokens')),
  field('cacheWrite', 'usage', () => t('cacheWriteColumn')),
  field('reasoning', 'diagnostics', () => t('reasoning'), true),
  field('retries', 'diagnostics', () => t('retryColumn')),
  field('delivery', 'diagnostics', () => t('delivery')),
  field('streamOutcome', 'diagnostics', () => t('streamOutcome')),
] as const

export type FieldId = typeof fields[number]['id']
export type FieldSelection = Record<FieldId, boolean>

export function defaultSelection(): FieldSelection {
  return Object.fromEntries(fields.map(f => [f.id, f.defaultOn])) as FieldSelection
}

type ColumnId = Exclude<FieldId, 'duration' | 'ttft'> | 'timing' | 'details'
export interface LogColumn {
  id: ColumnId
  label: string
  width: number
  numeric?: boolean
  help?: string
  flexible?: boolean
}

// Some measurements share a cell when both are selected. Produce one list for
// headers, values and the loading/empty span, even with only one metric enabled.
export function requestColumns(s: FieldSelection, costChars = 0): LogColumn[] {
  const en = language.value === 'en'
  const columns: LogColumn[] = []
  function add(id: ColumnId, label: string, width: number, numeric = false, help?: string) {
    columns.push({ id, label, width, numeric, help, flexible: id === 'route' || id === 'keyModel' })
  }
  if (s.time) add('time', t('time'), 96)
  if (s.keyModel) add('keyModel', t('keyModel'), 102)
  if (s.route) add('route', t('route'), 102)
  if (s.result) add('result', t('result'), en ? 136 : 128)
  if (s.endpoint) add('endpoint', t('endpoint'), 196)
  if (s.source) add('source', t('source'), 104)
  if (s.duration || s.ttft) {
    const label = s.duration && s.ttft ? t('timing') : s.duration ? t('totalTime') : 'TTFT'
    add('timing', label, en ? 140 : 116, true, s.ttft ? t('timingHelp') : undefined)
  }
  if (s.firstText) add('firstText', t('firstText'), en ? 168 : 120, true)
  if (s.tps) add('tps', 'TPS', 144, true)
  if (s.tokens) add('tokens', t('tokens'), en ? 148 : 144, true, s.cache ? t('cacheNote') : undefined)
  else if (s.cache) add('cache', t('cacheRate'), en ? 146 : 124, true, t('cacheNote'))
  if (s.cost) add('cost', t('cost'), Math.max(112, costChars * 8 + 20), true)
  if (s.reasoningTokens) add('reasoningTokens', t('reasoningTokens'), en ? 168 : 130, true)
  if (s.cacheWrite) add('cacheWrite', t('cacheWriteColumn'), en ? 153 : 134, true)
  if (s.reasoning) add('reasoning', t('reasoning'), en ? 166 : 111)
  if (s.retries) add('retries', l('fallback'), en ? 100 : 80, true)
  if (s.delivery) add('delivery', t('delivery'), en ? 182 : 152)
  if (s.streamOutcome) add('streamOutcome', t('streamOutcome'), en ? 171 : 126)
  add('details', t('details'), en ? 68 : 58)
  return columns
}
