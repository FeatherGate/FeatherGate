import { noticeText, type Notice } from './i18n/notice.ts'
import { computed } from 'vue'
import { errorRenderer, language } from './i18n/core.ts'
import { errorsText as t } from './i18n/messages/errors.ts'
import { timeText } from './i18n/messages/time.ts'
import { displayFormatter } from './i18n/time.ts'

const numbers = computed(() => new Intl.NumberFormat(language.value === 'en' ? 'en-US' : 'zh-CN'))

export function formatNumber(value: number | null | undefined): string {
  return numbers.value.format(value ?? 0)
}

export function formatPercent(value: number | null | undefined): string {
  const normalized = (value ?? 0) <= 1 ? (value ?? 0) * 100 : (value ?? 0)
  return `${normalized.toFixed(1)}%`
}

// 0.05 -> 5.0%. Unlike formatPercent, the value is always a ratio and may be missing.
export function formatRatio(value: number | null | undefined): string {
  return typeof value === 'number' && Number.isFinite(value) ? `${(value * 100).toFixed(1)}%` : '—'
}

// Three significant digits: 1.23M, 45.6K, 100K.
export function formatCompact(value: number | null | undefined): string {
  if (typeof value !== 'number' || !Number.isFinite(value)) return '—'
  for (const [scale, unit] of [[1e9, 'B'], [1e6, 'M'], [1e3, 'K']] as const) {
    // Compare after rounding, so 999,999 becomes 1M and not 1000K.
    if (Math.abs(value) < scale * 0.9995) continue
    const scaled = value / scale
    const digits = Math.abs(scaled) >= 100 ? 0 : Math.abs(scaled) >= 10 ? 1 : 2
    return `${Number(scaled.toFixed(digits))}${unit}`
  }
  return formatNumber(value)
}

// Context windows and price thresholds: up to two decimals, 128K, 8.19K, 1.05M.
export function formatLimit(value: number | null | undefined): string {
  if (value == null) return '—'
  for (const [scale, unit] of [[1e9, 'B'], [1e6, 'M'], [1e3, 'K']] as const) {
    if (value >= scale * 0.999995) return `${Number((value / scale).toFixed(2))}${unit}`
  }
  return formatNumber(value)
}

// Costs are stored as integer nano USD. Small amounts keep two significant digits.
export function formatMoney(nano: number | null | undefined): string {
  if (typeof nano !== 'number' || !Number.isFinite(nano)) return '—'
  if (nano === 0) return '$0'
  const usd = Math.abs(nano) / 1e9
  const digits = usd >= 100 ? 0 : usd >= 1 ? 2 : usd >= 0.01 ? 3 : Math.min(9, 1 - Math.floor(Math.log10(usd)))
  const text = usd.toLocaleString('en-US', { minimumFractionDigits: usd >= 1 && usd < 100 ? 2 : 0, maximumFractionDigits: digits })
  return `${nano < 0 ? '-' : ''}$${text}`
}

// Every digit of the stored amount, for tooltips and exports.
export function exactUSD(nano: number | null | undefined): string {
  if (typeof nano !== 'number' || !Number.isSafeInteger(nano)) return ''
  const digits = String(Math.abs(nano)).padStart(10, '0')
  return `${nano < 0 ? '-' : ''}${digits.slice(0, -9)}.${digits.slice(-9)}`.replace(/\.?0+$/, '')
}

const shortDate = displayFormatter({ month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
const clockTime = displayFormatter({ hour: '2-digit', minute: '2-digit' })
const fullDate = displayFormatter({ year: 'numeric', month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit' })

function displayDate(value: number | string | Date | null | undefined, format: Intl.DateTimeFormat): string {
  if (value == null || value === '') return '—'
  const date = typeof value === 'number' && value < 10_000_000_000 ? new Date(value * 1000) : new Date(value)
  return Number.isNaN(date.getTime()) ? String(value) : format.format(date)
}

export function formatDate(value: number | string | null | undefined): string {
  return displayDate(value, shortDate.value)
}

export function formatClock(value: number | string | Date): string {
  return displayDate(value, clockTime.value)
}

export function formatFullDate(value: number | string | Date): string {
  return displayDate(value, fullDate.value)
}

export function formatBytes(value: number | null | undefined): string {
  const bytes = value ?? 0
  if (bytes < 1024) return `${bytes} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let amount = bytes / 1024
  let unit = units[0]
  for (let index = 1; index < units.length && amount >= 1024; index += 1) {
    amount /= 1024
    unit = units[index]
  }
  return `${amount.toFixed(amount >= 10 ? 1 : 2)} ${unit}`
}

export function formatDuration(ms: number | null | undefined): string {
  if (ms === null || ms === undefined) return '—'
  if (ms < 1000) return `${ms} ms`
  return `${(ms / 1000).toFixed(ms < 10_000 ? 2 : 1)} s`
}

export function unwrapItems<T>(payload: unknown): T[] {
  const items = Array.isArray(payload)
    ? payload
    : payload && typeof payload === 'object' && Array.isArray((payload as { items?: unknown }).items)
      ? (payload as { items: unknown[] }).items
      : []
  return items.filter((item): item is T => item !== null && item !== undefined)
}

// Only known, gateway-owned codes are translated. Unknown and upstream
// messages remain intact in both languages, including the original ApiError.
const adminErrors = {
  cleanup_preview_stale: 'cleanupStale', cleanup_preview_required: 'cleanupRequired', invalid_provider_scope: 'providerScope',
  invalid_admin_credentials: 'credentialsInvalid', admin_changed: 'credentialsChanged',
  invalid_credentials: 'loginInvalid', login_rate_limited: 'loginRate', current_password_incorrect: 'oldPassword',
  authentication_required: 'session', session_expired: 'session', invalid_origin: 'origin', invalid_csrf: 'csrf',
  invalid_request_filter: 'invalidFilter', invalid_time_range: 'invalidRange', invalid_usage_query: 'invalidUsage',
  export_failed: 'exportFailed', invalid_response: 'invalidResponse', provider_key_required: 'providerKey', config_conflict: 'confirmAgain',
  provider_changed: 'providerChanged', model_not_missing: 'modelRecovered', route_model_changed: 'routeChanged',
} as const

export function errorNotice(reason: unknown): Notice {
  const code = (reason as { code?: unknown } | null)?.code
  if (typeof code === 'string' && Object.hasOwn(adminErrors, code)) {
    const key = adminErrors[code as keyof typeof adminErrors]
    const detail = ['invalid_usage_query', 'invalid_request_filter', 'invalid_time_range', 'invalid_admin_credentials'].includes(code)
      && reason instanceof Error ? reason.message : ''
    return () => t(key) + (detail ? ' ' + detail : '')
  }
  if (reason instanceof RangeError && reason.message === 'Invalid time value') return () => timeText('invalid')
  if (reason instanceof Error && reason.message) return errorRenderer(reason) ?? reason.message
  return () => t('failed')
}

export function errorMessage(reason: unknown): string {
  return noticeText(errorNotice(reason))
}
