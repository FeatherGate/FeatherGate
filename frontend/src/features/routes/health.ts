import { routeText as t } from '../../i18n/messages/routes.ts'
import { formatClock } from '../../format.ts'
import type { Route } from '../../types.ts'

// GET /admin/api/route-health, see internal/app/route_health.go.
export interface RouteHealth {
  route_id: number
  health: 'healthy' | 'degraded' | 'unknown'
  catalog_available?: boolean
  missing_streak: number
  last_attempt_at?: string | null
  cooldown_until?: string | null
  cooldown_reason?: string
}

export interface RouteProbe {
  attempts: number
  limit: number
  phase: string
  kind?: 'text' | 'stream' | 'catalog'
  next_kind?: 'text' | 'stream' | 'catalog'
  status?: string
  http_status?: number
  last_at?: string
  next_at?: string
}

export interface RouteAlert {
  probe?: RouteProbe
  id: number
  route_id?: number
  ack_token?: string
  kind: 'attempt_failure' | 'catalog_missing'
  provider_name: string
  upstream_model: string
  opened_at: string
  closed_at?: string | null
  recovered_at?: string | null
  attempts?: number
  failures?: number
  fallback_hidden_failures?: number
}

export interface ProviderAlert {
  provider_id: number
  provider_name: string
  last_sync_error: string
  ack_token?: string
}

export interface RouteHealthReport {
  items?: RouteHealth[]
  alerts?: RouteAlert[]
  // Absent on older gateways. An empty list supersedes the provider list's sync errors.
  provider_alerts?: ProviderAlert[]
}

export interface Acknowledgement {
  kind: 'route' | 'provider'
  id: number
  ack_token: string
}

export function acknowledgement(kind: Acknowledgement['kind'], id: number, token?: string): Acknowledgement | undefined {
  if (Number.isSafeInteger(id) && id > 0 && typeof token === 'string' && token.trim()) {
    return { kind, id, ack_token: token }
  }
}

export const isActive = (alert: RouteAlert) => !alert.closed_at && !alert.recovered_at

export function routeLink(alert: RouteAlert) {
  return alert.route_id && Number.isSafeInteger(alert.route_id) && alert.route_id > 0
    ? `#/routes?id=${alert.route_id}`
    : `#/routes?q=${encodeURIComponent(alert.upstream_model)}`
}

export const alertKinds: Record<RouteAlert['kind'], string> = {
  get attempt_failure() { return t('failure') },
  get catalog_missing() { return t('catalogMissing') },
}

function cooldownReason(reason?: string) {
  switch (reason) {
    case 'rate_limited': return t('rateLimit')
    case 'auth': return t('auth')
    case 'upstream_errors': return t('errors')
  }
}

const inCatalog = (route: Route, health?: RouteHealth) => health?.catalog_available ?? route.available

export function isDegraded(route: Route, health?: RouteHealth): boolean {
  return health?.health === 'degraded' || (health?.missing_streak ?? 0) > 0 || !inCatalog(route, health)
}

export function healthSummary(route: Route, health?: RouteHealth): string {
  const status = health?.missing_streak ? t('missingStreak', { count: health.missing_streak }) : t(inCatalog(route, health) ? 'available' : 'unavailable')
  const state = health?.health
  return t('summary', { status, health: t(state === 'healthy' || state === 'degraded' ? state : 'noSamples') })
}

// A route that is being skipped after errors, until the time shown.
export function cooldown(health: RouteHealth | undefined, now = Date.now()): { until: string; reason?: string } | null {
  const until = new Date(health?.cooldown_until ?? '')
  if (!(until.getTime() > now)) return null
  return { until: formatClock(until), reason: cooldownReason(health?.cooldown_reason) }
}
