import { usageText as t } from '../../i18n/messages/usage.ts'
import type { CostBreakdown } from './types.ts'
import { formatCompact, formatMoney, formatRatio } from '../../format.ts'

export interface CostPart {
  key: string
  label: string
  cost: number
  share: string
  detail: string
}

// How the cost splits at current Route prices, or null when nothing was priced.
export function costComposition(breakdown: CostBreakdown | null | undefined): { total: number; parts: CostPart[] } | null {
  if (!breakdown) return null
  const parts: Array<{ key: string; label: string; cost: number; amount: number }> = [
    { key: 'input', label: t('uncached'), cost: breakdown.input_cost_nano, amount: breakdown.uncached_input_tokens },
    { key: 'cached', label: t('cached'), cost: breakdown.cached_input_cost_nano, amount: breakdown.cached_input_tokens },
    { key: 'write', label: t('write'), cost: breakdown.cache_write_cost_nano, amount: breakdown.cache_write_tokens },
    { key: 'audio', label: t('audio'), cost: breakdown.audio_input_cost_nano ?? 0, amount: breakdown.audio_input_tokens ?? 0 },
    { key: 'output', label: t('outputPart'), cost: breakdown.output_cost_nano, amount: breakdown.output_tokens },
    { key: 'duration', label: t('durationPart'), cost: breakdown.audio_duration_cost_nano ?? 0, amount: breakdown.audio_duration_ms ?? 0 },
  ].filter(({ cost, amount }) => cost > 0 || amount > 0)
  const total = parts.reduce((sum, { cost }) => sum + cost, 0)
  if (!total) return null
  return {
    total,
    parts: parts.map(({ key, label, cost, amount }) => {
      const [quantity, unit, size] = key === 'duration' ? [`${(amount / 60_000).toFixed(1)} ${t('minute')}`, t('minute'), 60_000] : [`${formatCompact(amount)} tokens`, '1M', 1e6]
      const average = amount ? ` · ${t('average', { price: formatMoney(cost / amount * size), unit })}` : ''
      return { key, label, cost, share: formatRatio(cost / total), detail: `${quantity}${average}` }
    }),
  }
}
