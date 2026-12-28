import { routeText as t } from '../../i18n/messages/routes.ts'
import { formatLimit } from '../../format.ts'
import type { CostType, DiscoveredModel, Route, RoutePricing } from '../../types.ts'

export interface PriceForm {
  cost_type: CostType
  input_price: string
  output_price: string
  extended_pricing: Record<keyof RoutePricing, string>
}

// The form shows USD, plain token counts and multipliers; the API stores nano USD and thousandths.
export const pricingFields: Array<{ key: keyof RoutePricing; label: string; scale: number }> = [
  { key: 'cached_input_price_nano', get label() { return t('cachedPrice') }, scale: 1e9 },
  { key: 'cache_write_price_nano', get label() { return t('writePrice') }, scale: 1e9 },
  { key: 'audio_input_price_nano', get label() { return t('audioPrice') }, scale: 1e9 },
  { key: 'audio_minute_price_nano', get label() { return t('minutePrice') }, scale: 1e9 },
  { key: 'long_context_threshold_tokens', get label() { return t('threshold') }, scale: 1 },
  { key: 'long_context_input_multiplier_milli', get label() { return t('inputMultiplier') }, scale: 1000 },
  { key: 'long_context_output_multiplier_milli', get label() { return t('outputMultiplier') }, scale: 1000 },
]

const isAmount = (value: unknown): value is number => Number.isSafeInteger(value) && Number(value) >= 0
const usd = (nano: number) => String(nano / 1e9)

function extendedForm(pricing?: RoutePricing | null): PriceForm['extended_pricing'] {
  return Object.fromEntries(pricingFields.map(({ key, scale }) => {
    const value = pricing?.[key]
    return [key, isAmount(value) ? String(value / scale) : '']
  })) as PriceForm['extended_pricing']
}

export function priceForm(route: Route): PriceForm {
  return {
    cost_type: route.cost_type,
    input_price: route.input_price_nano == null ? '' : usd(route.input_price_nano),
    output_price: route.output_price_nano == null ? '' : usd(route.output_price_nano),
    extended_pricing: extendedForm(route.pricing),
  }
}

export function usdToNano(value: string): number | null {
  return value === '' ? null : Math.round(Number(value) * 1e9)
}

export function pricePayload(form: PriceForm) {
  const paid = form.cost_type === 'paid'
  const pricing: RoutePricing = {}
  if (paid) {
    for (const field of pricingFields) {
      const { key, scale } = field
      const text = String(form.extended_pricing[key]).trim()
      if (!text) continue
      const value = Number(text)
      const stored = Math.round(value * scale)
      const valid = scale === 1 ? Number.isSafeInteger(value) && value > 0 : value >= 0 && Number.isSafeInteger(stored)
      if (!valid) throw new Error(t(scale === 1 ? 'integerError' : 'amountError', { label: field.label }))
      pricing[key] = stored
    }
  }
  return {
    cost_type: form.cost_type,
    input_price_nano: paid ? usdToNano(form.input_price) : null,
    output_price_nano: paid ? usdToNano(form.output_price) : null,
    pricing,
  }
}

type Documented = RoutePricing & { input_price_nano?: number; output_price_nano?: number; url?: unknown; fetched_at?: unknown }

// Prices the gateway read from the official documentation of exactly this model.
export function documentedPricing(model: DiscoveredModel): { kind: 'tokens' | 'minutes'; price: Documented } | null {
  const price = model.metadata?.gateway_documented_pricing as (Documented & Record<'source' | 'model' | 'unit' | 'cost_type', unknown>) | null | undefined
  if (price?.source !== 'official_documentation' || price.model !== model.upstream_model || price.cost_type !== 'paid') return null
  const { input_price_nano: input, output_price_nano: output, audio_minute_price_nano: minute } = price
  if (price.unit === 'usd_per_million_tokens' && isAmount(input) && isAmount(output) && input + output > 0) return { kind: 'tokens', price }
  return price.unit === 'usd_per_minute' && isAmount(minute) && minute > 0 ? { kind: 'minutes', price } : null
}

export function defaultPrices(model: DiscoveredModel): PriceForm {
  const documented = documentedPricing(model)
  const tokens = documented?.kind === 'tokens' ? documented.price : null
  return {
    cost_type: documented ? 'paid' : 'unknown',
    input_price: tokens ? usd(tokens.input_price_nano ?? 0) : '',
    output_price: tokens ? usd(tokens.output_price_nano ?? 0) : '',
    extended_pricing: extendedForm(documented?.price),
  }
}

const amounts = (pricing: RoutePricing, labels: Array<[keyof RoutePricing, string]>) => labels.flatMap(([key, label]) => {
  const value = pricing[key]
  return isAmount(value) ? [`${label} $${usd(value)}`] : []
})

// What was filled in besides the standard token prices.
export function documentedExtras(pricing: RoutePricing): string[] {
  return amounts(pricing, [['cached_input_price_nano', t('cacheHit')], ['cache_write_price_nano', t('cacheWrite')], ['audio_input_price_nano', t('audioInput')]])
}

// Lines under the price of a route in the table.
export function priceNotes(route: Route): string[] {
  const pricing = route.pricing
  if (route.cost_type !== 'paid' || !pricing) return []
  const { audio_minute_price_nano: minute, long_context_threshold_tokens: threshold } = pricing
  const parts = amounts(pricing, [['cached_input_price_nano', t('cache')], ['cache_write_price_nano', t('write')], ['audio_input_price_nano', t('audioInput')]])
  const multiplier = (value?: number) => `×${isAmount(value) ? value / 1000 : 1}`
  return [
    isAmount(minute) ? t('audioRate', { amount: usd(minute) }) : '',
    parts.join(' · '),
    isAmount(threshold) && threshold > 0 ? `>${formatLimit(threshold)} ${multiplier(pricing.long_context_input_multiplier_milli)} / ${multiplier(pricing.long_context_output_multiplier_milli)}` : '',
  ].filter(Boolean)
}
