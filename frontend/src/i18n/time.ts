import { computed, ref } from 'vue'
import { language, localizedError, readPreference, savePreference } from './core.ts'
import { timeText } from './messages/time.ts'

// Display preferences never change the gateway's calendar, quotas or job schedule.
export const businessTimeZone = 'Asia/Shanghai'
export const browserTimeZone = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
const preferenceKey = 'gateway.console.timeZone'

function validZone(value: string | null): value is string {
  if (!value || value.length > 80) return false
  if (value === 'gateway' || value === 'local') return true
  try {
    new Intl.DateTimeFormat('en', { timeZone: value })
    return true
  } catch { return false }
}

const saved = readPreference(preferenceKey)
export const zonePreference = ref(validZone(saved) ? saved : 'gateway')
export const displayTimeZone = computed(() => {
  const zone = zonePreference.value
  return zone === 'gateway' ? businessTimeZone : zone === 'local' ? browserTimeZone : zone
})

export function setTimeZone(zone: string) {
  if (!validZone(zone)) return false
  zonePreference.value = zone
  savePreference(preferenceKey, zone)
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
  const candidates = new Set<number>()
  const day = 86_400_000
  for (const sample of [naive - day, naive, naive + day]) {
    const offset = Date.parse(localTimestamp(new Date(sample), zone) + 'Z') - sample
    const real = naive - offset
    if (Date.parse(localTimestamp(new Date(real), zone) + 'Z') === naive) candidates.add(real)
  }
  if (candidates.size === 0) throw clockError(() => timeText('gap', { zone }))
  if (candidates.size > 1) throw clockError(() => timeText('overlap', { zone }))
  return new Date([...candidates][0]).toISOString()
}

export function displayFormatter(options: Intl.DateTimeFormatOptions) {
  return computed(() => new Intl.DateTimeFormat(language.value === 'en' ? 'en-US' : 'zh-CN', {
    hourCycle: 'h23', ...options, timeZone: displayTimeZone.value,
  }))
}

const precise = displayFormatter({
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit',
  minute: '2-digit', second: '2-digit', fractionalSecondDigits: 3, timeZoneName: 'shortOffset',
})
export function formatBound(value: string): string {
  const ms = Date.parse(value)
  return Number.isFinite(ms) ? precise.value.format(ms) : '—'
}
