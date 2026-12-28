import { computed } from 'vue'
import { NONE, nameLabel } from './names.ts'
import type { Bucket, Dimension, RangeKey, UsageRoute } from './types.ts'
import { formatMoney } from '../../format.ts'
import { usageText as t } from '../../i18n/messages/usage.ts'

// Only identifiers are persisted in URLs and sent to the API.
export const ranges: RangeKey[] = ['today', '24h', '7d', '30d', '90d', 'all', 'custom']
export const buckets: Array<Bucket | 'auto'> = ['auto', 'hour', 'day', 'week']
export const bucketSummaries: Record<Bucket, string> = {
  get hour() { return t('hourly') },
  get day() { return t('daily') },
  get week() { return t('weekly') },
}

export const dimensions: Record<Dimension, string> = {
  key: 'Key', get model() { return t('model') }, route: 'Route', provider: 'Provider',
  get source() { return t('source') },
  get cost_type() { return t('costType') },
  get outcome() { return t('outcome') },
  get failure_kind() { return t('failureKind') },
  get effort() { return t('effort') },
  get endpoint() { return t('endpoint') },
  get delivery() { return t('delivery') },
  get stream_outcome() { return t('streamOutcome') },
}
export const filterDimensions = Object.keys(dimensions) as Dimension[]

// Values the server uses for groups that are not a recorded value.
export { NONE }
export const OTHER = '__other__'
const ALL = '__all__'

const valueLabels = computed((): Partial<Record<Dimension, Record<string, string>>> => ({
  source: { api: t('publicApi'), playground: 'Playground' },
  cost_type: { paid: t('paid'), free: t('free'), unknown: t('priceUnknown'), none: t('noRoute') },
  outcome: { success: t('success'), failure: t('failure'), running: t('running'), interrupted: t('interrupted') },
  failure_kind: {
    none: t('noFailure'), timeout_failover: t('timeoutFailover'), timeout_max_duration: t('timeoutDuration'), timeout_idle: t('timeoutIdle'),
    timeout_connect: t('timeoutConnect'), client_cancelled: t('clientCanceled'), other: t('failureOther'),
  },
  effort: { unspecified: t('unspecified') },
  endpoint: { unknown: t('legacy') },
  delivery: {
    native_stream: t('nativeStream'), nonstream: t('nonstream'), nonstream_synthesized: t('synthesized'),
    native_responses: t('nativeResponses'), legacy_stream: t('legacyStream'), unknown: t('notRecorded'),
  },
  stream_outcome: {
    complete: t('complete'), upstream_interrupted: t('upstreamInterrupted'), client_canceled: t('clientCanceled'),
    failed_before_stream: t('failedBeforeStream'), none: t('noStream'),
  },
}))

export function seriesLabel(dimension: Dimension | '', value: string, other = value === OTHER, distinct = true): string {
  if (other) return t('other')
  if (!dimension && value === ALL) return t('all')
  return valueLabel(dimension, value, distinct)
}

// Reserved grouping labels are not translations for user-supplied names.
export function valueLabel(dimension: Dimension | '', value: string, distinct = true): string {
  if (dimension === 'provider' || dimension === 'route') {
    if (value === NONE) {
      const label = dimension === 'provider' ? t('noProvider') : t('noRoute')
      return distinct ? label : `${label} / ${NONE}`
    }
    return nameLabel(value, distinct)
  }
  const labels = dimension && valueLabels.value[dimension]
  return labels && Object.hasOwn(labels, value) ? labels[value] : value
}

export function dimensionOptions(exclude: string[] = []): Array<[string, string]> {
  return Object.entries(dimensions).filter(([dimension]) => !exclude.includes(dimension))
}

export function routePrice(route: UsageRoute | undefined): string {
  if (!route) return t('deleted')
  if (route.cost_type === 'free') return t('free')
  if (route.cost_type !== 'paid') return t('priceUnknown')
  if (route.input_price_nano == null || route.output_price_nano == null) return t('priceUnset')
  const prices = t('prices', { input: formatMoney(route.input_price_nano), output: formatMoney(route.output_price_nano) })
  return route.cached_input_price_nano == null ? prices : `${prices} · ${t('cachedPrice', { price: formatMoney(route.cached_input_price_nano) })}`
}
