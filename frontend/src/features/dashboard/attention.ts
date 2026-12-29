import { dashboardText as t } from '../../i18n/messages/dashboard.ts'
import { formatDate, formatNumber } from '../../format.ts'
import type { Provider, Route } from '../../types.ts'
import { shortened, syncError } from '../providers/sync.ts'
import { acknowledgement, alertKinds, cooldown, isActive, routeLink, type Acknowledgement, type RouteHealthReport } from '../routes/health.ts'

export interface AttentionItem {
  key: string
  href: string
  ack?: Acknowledgement
  title: string
  text: string
  fullText?: string
}

// Only older gateways need separate cooldown and provider list fallbacks.
export function attentionItems(report: RouteHealthReport, routes: Route[], providers: Provider[], now = Date.now()): AttentionItem[] {
  const aliases = new Map(routes.map(route => [route.id, route.route_alias]))
  const alerts = (report.alerts ?? []).filter(isActive).map((alert) => ({
    href: routeLink(alert), ack: acknowledgement('route', alert.id, alert.ack_token),
    key: `alert-${alert.id}`, title: (alert.ack_token && alert.route_id && aliases.get(alert.route_id)) || `${alert.provider_name} / ${alert.upstream_model}`,
    text: [
      alert.ack_token && alert.route_id && aliases.has(alert.route_id) && `${alert.provider_name} / ${alert.upstream_model}`,
      alertKinds[alert.kind] ?? alertKinds.attempt_failure,
      formatDate(alert.opened_at),
      alert.failures != null && alert.attempts != null && t('failedAttempts', {
        failed: formatNumber(alert.failures), total: formatNumber(alert.attempts),
      }),
    ].filter(Boolean).join(' · '),
  }))
  if (report.provider_alerts) {
    const providers = report.provider_alerts.map(alert => ({
      key: `provider-${alert.provider_id}`, title: alert.provider_name,
      href: `#/providers?id=${alert.provider_id}`, ack: acknowledgement('provider', alert.provider_id, alert.ack_token),
      text: [t('syncFailed'), shortened(alert.last_sync_error.trim())].join(' · '), fullText: alert.last_sync_error,
    }))
    return [...alerts, ...providers]
  }
  const cooling = (report.items ?? []).flatMap((item) => {
    const state = cooldown(item, now)
    return state ? [{
      key: `cooldown-${item.route_id}`, href: `#/routes?id=${item.route_id}`, title: routes.find((route) => route.id === item.route_id)?.route_alias || `Route #${item.route_id}`,
      text: t('cooldown', { until: state.until, reason: state.reason ?? item.cooldown_reason ?? t('unknownReason') }),
    }] : []
  })
  const failedSyncs = providers.filter(syncError).map((provider) => ({ key: `provider-${provider.id}`, href: `#/providers?id=${provider.id}`, title: provider.name, text: shortened(syncError(provider)), fullText: provider.last_sync_error }))
  return [...alerts, ...cooling, ...failedSyncs]
}
