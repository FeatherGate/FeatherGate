import { computed, ref } from 'vue'
import { language, localizedError, readPreference, savePreference } from './core.ts'
import { zoneName } from './zoneNames.ts'
import { timeText } from './messages/time.ts'

// The report calendar follows the browser preference. Only the gateway's
// actual quota resets and scheduled jobs keep their independent clock.
export const businessTimeZone = 'Asia/Shanghai'
const localZone = () => Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
export const browserTimeZone = ref(localZone())

export function refreshLocalZone() {
  browserTimeZone.value = localZone()
}
const preferenceKey = 'gateway.console.timeZone'

function normalizedZone(value: string | null): string | null {
  if (!value || value.length > 80) return null
  if (value === 'gateway' || value === 'local') return value
  try {
    // Keep hand-entered aliases and offset spellings consistent across the
    // picker, the top bar, the API and other tabs.
    return new Intl.DateTimeFormat('en', { timeZone: value }).resolvedOptions().timeZone
  } catch { return null }
}

export const zonePreference = ref(normalizedZone(readPreference(preferenceKey)) ?? 'gateway')
export const displayTimeZone = computed(() => {
  const zone = zonePreference.value
  return zone === 'gateway' ? businessTimeZone : zone === 'local' ? browserTimeZone.value : zone
})
export const selectedZoneName = computed(() => zoneName(displayTimeZone.value))

export function utcOffset(zone: string, ms: number): string {
  const format = new Intl.DateTimeFormat('en', { timeZone: zone, timeZoneName: 'shortOffset' })
  const value = format.formatToParts(ms).find(part => part.type === 'timeZoneName')?.value
  return value?.replace(/^GMT/, 'UTC').replace(/^UTC[+-]0$/, 'UTC') || ''
}

// Build labels only for the time-zone picker. Cache offset strings rather
// than hundreds of formatters. Every newly opened picker gets fresh offsets,
// even when the time change happens partway through a UTC hour.
const offsets = new Map<string, string>()
let offsetInstant = -1
export function zoneOption(zone: string, now: number): string {
  const label = zoneName(zone)
  if (zone === 'UTC' || label.startsWith('UTC+') || label.startsWith('UTC-')) return label
  if (now !== offsetInstant) {
    offsets.clear()
    offsetInstant = now
  }
  if (!offsets.has(zone)) offsets.set(zone, utcOffset(zone, now))
  const offset = offsets.get(zone)
  if (!offset || offset === label) return label
  return language.value === 'en' ? label + ' (' + offset + ')' : label + '（' + offset + '）'
}

export function syncTimeZone(event: StorageEvent) {
  if (event.key !== preferenceKey && event.key !== null) return
  try {
    if (event.storageArea !== window.localStorage) return
    const stored = event.storageArea.getItem(preferenceKey)
    if (stored === 'local') refreshLocalZone()
    zonePreference.value = normalizedZone(stored) ?? 'gateway'
  } catch { /* Keep the current tab usable when storage is blocked. */ }
}

export function setTimeZone(zone: string) {
  const valid = normalizedZone(zone)
  if (valid == null) return false
  if (valid === 'local') refreshLocalZone()
  zonePreference.value = valid
  savePreference(preferenceKey, valid)
  return true
}

const formatters = new Map<string, Intl.DateTimeFormat>()
function wallFormatter(zone: string) {
  const cached = formatters.get(zone)
  if (cached) return cached
  const formatter = new Intl.DateTimeFormat('en-CA', {
    timeZone: zone, calendar: 'gregory', numberingSystem: 'latn', year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
  })
  formatters.set(zone, formatter)
  return formatter
}

function localTimestamp(date: Date, zone: string): string {
  const parts = Object.fromEntries(wallFormatter(zone).formatToParts(date).map(p => [p.type, p.value]))
  const ms = date.getUTCMilliseconds()
  return `${parts.year.padStart(4, '0')}-${parts.month}-${parts.day}T${parts.hour}:${parts.minute}:${parts.second}${ms ? '.' + String(ms).padStart(3, '0') : ''}`
}

const dayMS = 86_400_000
const isoDate = /^[1-9]\d{3}-\d\d-\d\d$/

export function calendarDate(ms: number, zone = displayTimeZone.value): string {
  return Number.isFinite(ms) ? localTimestamp(new Date(ms), zone).slice(0, 10) : ''
}

// Calendar arithmetic deliberately uses a date without a local UTC offset.
// Two consecutive dates in a time zone need not be 24 hours apart.
export function addCalendarDays(date: string, amount: number): string {
  if (!isoDate.test(date) || !Number.isSafeInteger(amount)) return ''
  const ms = Date.parse(date + 'T00:00:00Z')
  if (!Number.isFinite(ms) || new Date(ms).toISOString().slice(0, 10) !== date) return ''
  const next = new Date(ms + amount * dayMS)
  return Number.isFinite(+next) && next.getUTCFullYear() >= 1000 && next.getUTCFullYear() <= 9999
    ? next.toISOString().slice(0, 10) : ''
}

// A calendar boundary uses the earliest valid instant, unlike a manually
// entered wall time which must be unambiguous.
export function dayStart(date: string, zone = displayTimeZone.value): number {
  if (!addCalendarDays(date, 0)) return NaN
  const local = date + 'T00:00:00'
  const naive = Date.parse(local + 'Z')
  const candidates = possibleInstants(naive, zone)
  if (candidates.size) return Math.min(...candidates)
  // A few zones skip midnight. Locate the first representable time on
  // that date. A skipped calendar date (e.g. Apia 2011-12-30) has none.
  let lo = naive - 2 * dayMS, hi = naive + 2 * dayMS
  while (lo + 1 < hi) {
    const mid = lo + Math.floor((hi - lo) / 2)
    if (calendarDate(mid, zone) < date) lo = mid
    else hi = mid
  }
  return calendarDate(hi, zone) === date ? hi : NaN
}

function possibleInstants(naive: number, zone: string) {
  const candidates = new Set<number>()
  for (const sample of [naive - dayMS, naive, naive + dayMS]) {
    const offset = Date.parse(localTimestamp(new Date(sample), zone) + 'Z') - sample
    const real = naive - offset
    if (Date.parse(localTimestamp(new Date(real), zone) + 'Z') === naive) candidates.add(real)
  }
  return candidates
}

// ISO instants carried by links remain untouched in the query model.
export function wallTime(instant: string, zone = displayTimeZone.value): string {
  if (!/^[1-9]\d{3}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(instant)) return ''
  const date = new Date(instant)
  return Number.isFinite(date.getTime()) ? localTimestamp(date, zone) : ''
}

// Resolve a manually edited wall time independently of the host zone. Check
// both sides of a possible transition. Never guess which occurrence of a
// repeated hour was intended, or silently roll a missing hour forward.
function clockError(message: () => string) {
  return localizedError(message, new RangeError())
}

export function wallInstant(local: string, zone = displayTimeZone.value): string {
  const invalid = () => clockError(() => timeText('invalid'))
  if (!/^[1-9]\d{3}-\d\d-\d\dT\d\d:\d\d(?::\d\d(?:\.\d{1,3})?)?$/.test(local)) throw invalid()
  const naive = Date.parse(local + 'Z')
  if (!Number.isFinite(naive) || new Date(naive).toISOString().slice(0, 16) !== local.slice(0, 16)) throw invalid()
  const candidates = possibleInstants(naive, zone)
  if (candidates.size === 0) throw clockError(() => timeText('gap', { zone: zoneName(zone) }))
  if (candidates.size > 1) throw clockError(() => timeText('overlap', { zone: zoneName(zone) }))
  return new Date([...candidates][0]).toISOString()
}

export function displayFormatter(options: Intl.DateTimeFormatOptions) {
  return computed(() => new Intl.DateTimeFormat(language.value === 'en' ? 'en-US' : 'zh-CN', {
    hourCycle: 'h23', ...options, timeZone: displayTimeZone.value,
  }))
}

// Test the instant rather than its neighbors. A clock can roll back by
// more than one hour and a request may only include one side of the fold.
export function repeatedTime(ms: number, zone = displayTimeZone.value): boolean {
  const local = localTimestamp(new Date(ms), zone)
  return possibleInstants(Date.parse(local + 'Z'), zone).size > 1
}

// Applied log filters retain meaningful sub-second precision. Only a repeated
// wall time needs an offset to distinguish its two occurrences.
export function formatBound(value: string): string {
  const ms = Date.parse(value)
  if (!Number.isFinite(ms)) return '—'
  const zone = displayTimeZone.value
  const local = localTimestamp(new Date(ms), zone)
  const display = (local.endsWith(':00') ? local.slice(0, -3) : local).replaceAll('-', '/').replace('T', ' ')
  if (!repeatedTime(ms, zone)) return display
  return display + ' ' + utcOffset(zone, ms)
}

// For a configured gateway event, first determine its actual next instant,
// then display it in the operator's zone. Never move the event itself.
export function scheduleInstant(hour: number, minute = 0, now = Date.now()): number {
  const date = calendarDate(now, businessTimeZone)
  const start = dayStart(date, businessTimeZone)
  let at = start + (60 * hour + minute) * 60_000
  if (at <= now) at += dayMS // The gateway's current UTC+8 clock has no DST.
  return at
}

export function scheduleTime(hour: number, minute = 0, now = Date.now()): string {
  return localTimestamp(new Date(scheduleInstant(hour, minute, now)), displayTimeZone.value).slice(11, 16)
}

export function businessDayRange(date: string): string {
  const start = dayStart(date, businessTimeZone)
  const end = dayStart(addCalendarDays(date, 1), businessTimeZone)
  if (!Number.isFinite(start) || !Number.isFinite(end)) return '—'
  const a = localTimestamp(new Date(start), displayTimeZone.value)
  const b = localTimestamp(new Date(end), displayTimeZone.value)
  const day = a.slice(0, 10)
  const range = a.endsWith('T00:00:00') && b.endsWith('T00:00:00') ? day
    : a.slice(0, 16).replace('T', ' ') + ' – ' + b.slice(a.slice(0, 4) === b.slice(0, 4) ? 5 : 0, 16).replace('T', ' ')
  return range + ' · ' + selectedZoneName.value
}
