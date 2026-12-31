import { scheduleInstant } from '../../i18n/time.ts'
import type { Provider } from '../../types.ts'

// A provider can retain the old schedule while auto-sync is off. An expired
// timestamp may even have a different UTC offset in the operator's zone.
export function nextProviderSync(value: Provider['next_sync_at'], now = Date.now()): number {
  const ms = typeof value === 'number'
    ? (value < 10_000_000_000 ? value * 1000 : value)
    : Date.parse(value ?? '')
  return Number.isFinite(ms) && ms > now ? ms : scheduleInstant(4, 0, now)
}

export function syncError(provider: Provider): string {
  return provider.last_sync_error?.trim() ?? ''
}

export function shortened(text: string, limit = 160): string {
  const characters = [...text]
  return characters.length > limit ? `${characters.slice(0, limit - 1).join('')}…` : text
}
