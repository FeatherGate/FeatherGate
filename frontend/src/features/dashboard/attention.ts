import { dashboardText as t } from '../../i18n/messages/dashboard.ts'
import { formatDate, formatNumber } from '../../format.ts'
import type { Provider, Route } from '../../types.ts'
import { shortened, syncError } from '../providers/sync.ts'
import { alertKinds, cooldown, type RouteHealthReport } from '../routes/health.ts'

export interface AttentionItem {
  key: string
  title: string
  text: string
  fullText?: string
}

// What an operator should look at: open route alerts, routes being skipped and failed syncs.
export function attentionItems(report: RouteHealthReport, routes: Route[], providers: Provider[], now = Date.now()): AttentionItem[] {
  const alerts = (report.alerts ?? []).filter((alert) => alert.closed_at == null).map((alert) => ({
    key: `alert-${alert.id}`, title: `${alert.provider_name} / ${alert.upstream_model}`,
    text: [
      alertKinds[alert.kind] ?? alertKinds.attempt_failure,
      formatDate(alert.opened_at),
      alert.failures != null && alert.attempts != null && t('failedAttempts', {
        failed: formatNumber(alert.failures), total: formatNumber(alert.attempts),
      }),
    ].filter(Boolean).join(' · '),
  }))
  const cooling = (report.items ?? []).flatMap((item) => {
    const state = cooldown(item, now)
    return state ? [{
      key: `cooldown-${item.route_id}`, title: routes.find((route) => route.id === item.route_id)?.route_alias || `Route #${item.route_id}`,
      text: t('cooldown', { until: state.until, reason: state.reason ?? item.cooldown_reason ?? t('unknownReason') }),
    }] : []
  })
  const failedSyncs = providers.filter(syncError).map((provider) => ({ key: `provider-${provider.id}`, title: provider.name, text: shortened(syncError(provider)), fullText: provider.last_sync_error }))
  return [...alerts, ...cooling, ...failedSyncs]
}
