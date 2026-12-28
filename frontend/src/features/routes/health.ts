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

export interface RouteAlert {
  id: number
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

export interface RouteHealthReport {
  items?: RouteHealth[]
  alerts?: RouteAlert[]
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
