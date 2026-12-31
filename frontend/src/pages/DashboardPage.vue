<script setup lang="ts">
import { dashboardText as t } from '../i18n/messages/dashboard.ts'
import { businessTimeZone, displayTimeZone } from '../i18n/time.ts'
import { computed, onMounted, ref, shallowRef, watch } from 'vue'
import { localizedError } from '../i18n/core.ts'
import { api } from '../api.ts'
import { useLatestRead } from '../useLatestRead.ts'
import PageHeader from '../components/PageHeader.vue'
import SettingHelp from '../components/SettingHelp.vue'
import TableWrap from '../components/TableWrap.vue'
import AttentionPanel from '../features/dashboard/AttentionPanel.vue'
import RequestOutcome from '../components/RequestOutcome.vue'
import { normalizeRequestRecord } from '../diagnostics.ts'
import type { DashboardData, RequestRecord } from '../types.ts'
import { errorMessage, formatCompact, formatDate, formatDuration, formatNumber, formatRatio } from '../format.ts'

const data = ref<DashboardData | null>(null)
const read = useLatestRead()
const loading = ref(false)
const error = shallowRef<unknown>()

function requestDuration(request: RequestRecord) {
  if (request.state === 'interrupted') return '—'
  if (request.state !== 'running') return formatDuration(request.duration_ms)
  const started = new Date(request.started_at).getTime()
  return Number.isFinite(started) ? t('elapsed', { duration: formatDuration(Math.max(0, Date.now() - started)) }) : '—'
}

function completionDetails(d: DashboardData) {
  const successes = d.today_successes == null ? '' : t('successes', { n: formatNumber(d.today_successes) })
  return t('completionDetails', { finished: formatNumber(d.today_finished), successes })
}

const metrics = computed(() => {
  const d = data.value
  if (!d) return []
  return [
    { label: t('input'), value: formatNumber(d.today_input_tokens) },
    { label: t('output'), value: formatNumber(d.today_output_tokens) },
    {
      label: t('todayCost'),
      value: d.today_cost ? `$${d.today_cost}` : d.today_finished ? t('unknown') : '—',
      help: t('costHelp'),
      note: d.unknown_cost_requests ? t('unknownCosts', { n: formatNumber(d.unknown_cost_requests) }) : '',
    },
  ]
})

const resources = computed(() => {
  const d = data.value
  if (!d) return []
  return [
    { label: t('providers'), count: d.provider_count },
    { label: t('routes'), count: d.enabled_route_count },
    { label: t('groups'), count: d.model_group_count },
    { label: t('keys'), count: d.downstream_key_count },
  ]
})

const selectedDate = ref('')
const selectedDay = computed(() => data.value?.request_days.find(day => day.label === selectedDate.value))
function daySummary(day: DashboardData['request_days'][number]) {
  return t('day', { day: day.label, count: formatNumber(day.requests), input: formatNumber(day.input_tokens), output: formatNumber(day.output_tokens) })
}

const maxRequests = computed(() => Math.max(0, ...(data.value?.request_days.map((item) => item.requests) ?? [])))
const routeLimit = 6
const groupLimit = 7
const maxRoute = computed(() => Math.max(1, ...(data.value?.route_usage.map((item) => item.value) ?? [1])))
const groupTotal = computed(() => {
  if (!data.value) return 0
  // Older gateways return up to 20 groups without a denominator.
  const { group_total, group_share } = data.value
  return group_total ?? (group_share.length < 20 ? group_share.reduce((sum, item) => sum + item.value, 0) : 0)
})

async function load() {
  const signal = read.start()
  loading.value = true
  error.value = undefined
  try {
    const zone = displayTimeZone.value
    const payload = await api<Record<string, unknown>>('/dashboard?' + new URLSearchParams({ timezone: zone }), { signal })
    if (signal.aborted) return
    if ((payload.timezone ?? businessTimeZone) !== zone) throw localizedError(() => t('wrongZone'))
    const recentPayload = payload.recent && typeof payload.recent === 'object' ? payload.recent as { items?: Array<Record<string, unknown>> } : {}
    const todayCostNano = typeof payload.today_cost_nano === 'number' ? payload.today_cost_nano : null
    const todayRequests = Number(payload.today_requests ?? 0)
    const todayRunning = Number(payload.today_running ?? 0)
    const finished = Number(payload.today_finished ?? todayRequests - todayRunning)
    data.value = {
      today_requests: todayRequests,
      today_running: todayRunning,
      running: typeof payload.running === 'number' ? payload.running : null,
      today_finished: finished,
      today_successes: typeof payload.today_successes === 'number' ? payload.today_successes : null,
      today_incomplete: typeof payload.today_incomplete === 'number' ? payload.today_incomplete : null,
      today_input_tokens: Number(payload.today_input_tokens ?? 0),
      today_output_tokens: Number(payload.today_output_tokens ?? 0),
      today_cost: todayCostNano == null ? null : (todayCostNano / 1_000_000_000).toFixed(6),
      unknown_cost_requests: Number(payload.unknown_cost_requests ?? 0),
      today_success_rate: finished > 0 && typeof payload.today_success_rate === 'number' ? payload.today_success_rate : null,
      group_total: typeof payload.group_total === 'number' ? payload.group_total : null,
      provider_count: Number(payload.provider_count ?? 0),
      enabled_route_count: Number(payload.enabled_route_count ?? payload.route_count ?? 0),
      model_group_count: Number(payload.model_group_count ?? payload.group_count ?? 0),
      downstream_key_count: Number(payload.downstream_key_count ?? payload.key_count ?? 0),
      recent_requests: (recentPayload.items ?? []).map(normalizeRequestRecord),
      request_days: (Array.isArray(payload.request_days) ? payload.request_days : Array.isArray(payload.days) ? payload.days : []).map((item) => {
        const day = item as Record<string, unknown>
        return { label: String(day.label ?? day.day ?? ''), requests: Number(day.requests ?? 0), input_tokens: Number(day.input_tokens ?? 0), output_tokens: Number(day.output_tokens ?? 0) }
      }),
      group_share: (Array.isArray(payload.group_share) ? payload.group_share : []).map((item) => {
        const value = item as Record<string, unknown>
        return { label: String(value.label ?? ''), value: Number(value.value ?? 0) }
      }),
      route_usage: (Array.isArray(payload.route_usage) ? payload.route_usage : []).map((item) => {
        const value = item as Record<string, unknown>
        return { label: String(value.label ?? ''), value: Number(value.value ?? 0) }
      }),
    }
  } catch (reason) {
    if (!signal.aborted) error.value = reason
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

onMounted(load)
watch(displayTimeZone, () => {
  // Do not leave the previous calendar's totals under a new time zone.
  data.value = null
  selectedDate.value = ''
  void load()
}, { flush: 'sync' })
</script>

<template>
  <div>
    <PageHeader :title="t('title')">
      <template #actions>
        <a v-if="data" class="text-button" href="#/requests?outcome=running">{{ t('running') }}{{ data.running == null ? '' : ` ${formatNumber(data.running)}` }}</a>
        <button class="button button--secondary" type="button" @click="load">{{ t('refresh') }}</button>
      </template>
    </PageHeader>

    <p v-if="error" class="form-error" role="alert">{{ errorMessage(error) }}</p>
    <div v-if="loading && !data" class="panel loading-panel">{{ t('loading') }}</div>

    <template v-if="data">
      <section class="metric-grid">
        <article class="metric-card">
          <p class="dashboard-heading">{{ t('today', { n: formatNumber(data.today_running) }) }}<SettingHelp :label="t('todayLabel')" :text="completionDetails(data)" /></p>
          <strong>{{ formatNumber(data.today_requests) }}</strong>
          <span v-if="!data.today_finished">{{ t('noCompletions') }}</span>
          <span v-else :class="{ 'gw-pages-warning': data.today_success_rate != null && data.today_success_rate < 0.9 }">{{ t('completion', { rate: formatRatio(data.today_success_rate) }) }}<template v-if="data.today_incomplete != null"> · {{ t('incomplete', { n: formatNumber(data.today_incomplete) }) }}</template></span>
        </article>
        <article v-for="metric in metrics" :key="metric.label" class="metric-card">
          <p class="dashboard-heading">{{ metric.label }}<SettingHelp v-if="metric.help" :label="metric.label" :text="metric.help" /></p>
          <strong>{{ metric.value }}</strong>
          <span v-if="metric.note">{{ metric.note }}</span>
        </article>
      </section>

      <AttentionPanel :dashboard="data" />

      <section class="compact-stats panel">
        <div v-for="item in resources" :key="item.label">
          <span>{{ item.label }}</span>
          <strong>{{ formatNumber(item.count) }}</strong>
        </div>
      </section>

      <section class="dashboard-grid dashboard-grid--three">
        <article class="panel chart-card">
          <header>
            <div class="dashboard-heading">
              <h2>{{ t('groupShare') }}<template v-if="data.group_share.length > groupLimit"> · {{ t('top', { count: groupLimit }) }}</template></h2>
              <SettingHelp v-if="data.group_share.length > groupLimit" :label="t('groupShare')" :text="t('groupBasis')" />
            </div>
          </header>
          <p v-if="data.group_share.length && !groupTotal" class="inline-warning">{{ t('missingTotal') }}</p>
          <div v-if="data.group_share.length" class="rank-list group-share-list">
            <div v-for="item in data.group_share.slice(0, groupLimit)" :key="item.label">
              <span>{{ item.label }}</span><strong>{{ formatRatio(groupTotal ? item.value / groupTotal : null) }}</strong>
              <i><b :style="{ width: `${groupTotal ? (item.value / groupTotal) * 100 : 0}%` }" /></i>
            </div>
          </div>
          <p v-else class="empty-text">{{ t('noGroups') }}</p>
        </article>

        <article class="panel chart-card">
          <header>
            <h2>{{ t('traffic') }}</h2>
            <span class="legend"><i /> {{ t('requests') }}</span>
          </header>
          <template v-if="maxRequests">
            <div class="bar-chart" role="group" :aria-label="t('chart')">
              <button v-for="day in data.request_days" :key="day.label" class="bar-chart__item" type="button"
                :title="daySummary(day)" :aria-label="daySummary(day)" :aria-pressed="day.label === selectedDate"
                @click="selectedDate = selectedDate === day.label ? '' : day.label">
                <span class="bar-chart__value">{{ formatCompact(day.requests) }}</span>
                <span class="bar-chart__track"><i v-if="day.requests" :style="{ height: `${(day.requests / maxRequests) * 100}%` }" /></span>
                <small>{{ day.label.slice(5) }}</small>
              </button>
            </div>
            <p v-if="selectedDay" class="day-summary" role="status">{{ daySummary(selectedDay) }}</p>
          </template>
          <p v-else class="empty-text">{{ t('noTraffic') }}</p>
        </article>

        <article class="panel chart-card">
          <header>
            <div class="dashboard-heading">
              <h2>{{ t('routeUsage') }}<template v-if="data.route_usage.length > routeLimit"> · {{ t('top', { count: routeLimit }) }}</template></h2>
              <SettingHelp v-if="data.route_usage.length > routeLimit" :label="t('routeUsage')" :text="t('routeBasis')" />
            </div>
          </header>
          <div v-if="data.route_usage.length" class="rank-list">
            <div v-for="(item, index) in data.route_usage.slice(0, routeLimit)" :key="index">
              <span>{{ item.label }}</span><strong>{{ formatNumber(item.value) }}</strong>
              <i><b :style="{ width: `${Math.max(3, (item.value / maxRoute) * 100)}%` }" /></i>
            </div>
          </div>
          <p v-else class="empty-text">{{ t('noRouteUsage') }}</p>
        </article>
      </section>

      <section class="panel">
        <header class="panel-header">
          <h2>{{ t('recent') }}</h2>
          <a class="text-button" href="#/requests">{{ t('all') }}</a>
        </header>
        <TableWrap>
          <table>
            <thead><tr><th>{{ t('time') }}</th><th>{{ t('key') }}</th><th>{{ t('model') }}</th><th>{{ t('route') }}</th><th>{{ t('outcome') }}</th><th>{{ t('duration') }}</th></tr></thead>
            <tbody>
              <tr v-for="request in data.recent_requests" :key="request.id">
                <td>{{ formatDate(request.started_at) }}</td><td>{{ request.key_name }}</td><td><code>{{ request.client_model }}</code></td>
                <td>{{ request.actual_route ?? '—' }}</td><td><RequestOutcome :success="request.success" :diagnostics="request.diagnostics" :state="request.state" :http-status="request.status_code" :http-prefix="request.source === 'playground' ? t('simulated') : ''" /></td>
                <td>{{ requestDuration(request) }}</td>
              </tr>
              <tr v-if="!data.recent_requests.length"><td colspan="6" class="empty-cell">{{ t('noRecords') }}</td></tr>
            </tbody>
          </table>
        </TableWrap>
      </section>
    </template>
  </div>
</template>

<style scoped>
.dashboard-heading { display: flex; align-items: center; min-width: 0; gap: 2px; overflow-wrap: anywhere; }
.dashboard-heading :deep(.setting-help) { margin-block: -5px; }
.metric-card strong { overflow-wrap: anywhere; }
.compact-stats > div { min-width: 0; flex-wrap: wrap; gap: 6px; }
.compact-stats strong { overflow-wrap: anywhere; }
.chart-card > header, .panel-header { flex-wrap: wrap; }
.bar-chart__item { border: 0; padding: 0; background: transparent; cursor: pointer; border-radius: 5px; }
.bar-chart__item:focus-visible { outline: 2px solid var(--accent-dark); outline-offset: 2px; }
.bar-chart__item[aria-pressed=true] { background: var(--accent-soft); }
.bar-chart__item[aria-pressed=true] > span { color: var(--accent-dark); }
.day-summary { margin: 0 16px 16px; padding: 8px 12px; font-size: 13px; color: var(--accent-dark); background: var(--accent-soft); border-radius: 8px; }
@media (max-width: 1040px) {
  .metric-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .compact-stats { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .compact-stats > div { padding: 12px; }
  .compact-stats > div:nth-child(2) { border-right: 0; }
  .compact-stats > div:nth-child(-n+2) { border-bottom: 1px solid var(--line); }
}
@media (max-width: 540px) {
  .compact-stats > div { flex-direction: column; align-items: flex-start; }
  .bar-chart { gap: 5px; padding-inline: 10px; }
  .bar-chart__value { font-size: 10px; }
}
@media (max-width: 370px) {
  .metric-grid { grid-template-columns: minmax(0, 1fr); }
}
</style>
