import { onBeforeUnmount, onMounted, reactive, ref, shallowRef } from 'vue'
import { api, ApiError, jsonBody } from '../../api.ts'
import { errorNotice } from '../../format.ts'
import { noticeRef } from '../../i18n/notice.ts'
import { routeText as t } from '../../i18n/messages/routes.ts'
import { reportRows } from '../../reportRows.ts'
import { useLatestRead } from '../../useLatestRead.ts'
import type { Acknowledgement, RouteHealthReport } from './health.ts'

function parseReport(payload: unknown): RouteHealthReport {
  const items = reportRows(payload)
  const fields = payload && typeof payload === 'object' ? payload : {}
  const alerts = 'alerts' in fields ? reportRows(payload, 'alerts') : []
  const provider_alerts = 'provider_alerts' in fields ? reportRows(payload, 'provider_alerts') : undefined
  if (provider_alerts?.some(row => !Number.isSafeInteger(row.provider_id) || typeof row.last_sync_error !== 'string')) {
    throw new TypeError()
  }
  return { items, alerts, provider_alerts } as unknown as RouteHealthReport
}

function withoutAlert(report: RouteHealthReport, ack: Acknowledgement): RouteHealthReport {
  if (ack.kind === 'route') {
    return { ...report, alerts: report.alerts?.filter(row => row.id !== ack.id || row.ack_token !== ack.ack_token) }
  }
  return { ...report, provider_alerts: report.provider_alerts?.filter(row => row.provider_id !== ack.id || row.ack_token !== ack.ack_token) }
}

// A write can finish after the user follows a link between Dashboard and Routes.
// Only mounted readers receive the result. No incident list is cached across pages.
const readers = new Set<(ack: Acknowledgement) => void>()
const pending = reactive(new Set<string>())
const key = (ack: Acknowledgement) => `${ack.kind}:${ack.id}:${ack.ack_token}`
export const acknowledging = (ack: Acknowledgement) => pending.has(key(ack))

export async function acknowledge(ack: Acknowledgement) {
  const id = key(ack)
  if (pending.has(id)) return
  pending.add(id)
  try {
    const answer = await api<{ ok: boolean }>('/route-health/acknowledge', { method: 'POST', body: jsonBody(ack) })
    if (answer?.ok !== true) throw new TypeError()
    for (const remove of readers) remove(ack)
  } finally {
    pending.delete(id)
  }
}

export function useRouteHealth() {
  const report = shallowRef<RouteHealthReport | null>(null)
  const error = noticeRef()
  const loading = ref(false)
  const changed = ref(false)
  const read = useLatestRead()
  let mounted = false
  let timer: number | undefined
  // Only writes crossing this GET must be folded into its answer. A new token
  // for the same provider or route incident belongs to a different alert.
  let changes: Acknowledgement[] = []

  function remove(ack: Acknowledgement) {
    changed.value = false
    if (report.value) report.value = withoutAlert(report.value, ack)
    if (loading.value) changes.push(ack)
  }

  function pause() {
    window.clearTimeout(timer)
    read.cancel()
    loading.value = false
    changes = []
  }

  async function refresh() {
    pause()
    changed.value = false
    if (!mounted || document.hidden) return
    const signal = read.start()
    loading.value = true
    try {
      const payload = await api<unknown>('/route-health?active=1', { signal })
      if (signal.aborted) return
      report.value = changes.reduce(withoutAlert, parseReport(payload))
      error.value = ''
    } catch (reason) {
      if (!signal.aborted) error.value = reason instanceof ApiError ? errorNotice(reason) : () => t('healthInvalid')
    } finally {
      if (!signal.aborted) {
        loading.value = false
        changes = []
        timer = window.setTimeout(refresh, 60_000)
      }
    }
  }

  function stale() {
    void refresh()
    changed.value = true
  }

  onMounted(() => {
    mounted = true
    readers.add(remove)
    document.addEventListener('visibilitychange', refresh)
  })
  onBeforeUnmount(() => {
    mounted = false
    readers.delete(remove)
    document.removeEventListener('visibilitychange', refresh)
    pause()
  })
  return { report, error, loading, refresh, changed, stale }
}
