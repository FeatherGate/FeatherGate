import { requestsText as t } from '../../i18n/messages/requests.ts'
import type { RequestRecord } from '../../types.ts'

export function requestCost(r: RequestRecord): { text: string; title?: string } {
  if (r.state) return { text: '—' }
  if (!r.cost) return { text: t('unknown') }
  // Keep the detail view's eight decimals without rounding off a ninth digit.
  const [whole, fraction = ''] = r.cost.split('.')
  return { text: `$${r.cost}`, title: `$${whole}.${fraction.padEnd(8, '0')}` }
}
