<script setup lang="ts">
import { dashboardText as t } from '../i18n/messages/dashboard.ts'
import { businessTimeZone, displayTimeZone } from '../i18n/time.ts'
import { computed, onActivated, onMounted, ref, shallowRef } from 'vue'
import { api } from '../api.ts'
import { useLatestRead } from '../useLatestRead.ts'
import PageHeader from '../components/PageHeader.vue'
import TableWrap from '../components/TableWrap.vue'
import AttentionPanel from '../features/dashboard/AttentionPanel.vue'
import RequestOutcome from '../components/RequestOutcome.vue'
import { normalizeRequestRecord } from '../diagnostics.ts'
import type { DashboardData, RequestRecord } from '../types.ts'
import { errorMessage, formatDate, formatDuration, formatNumber, formatRatio } from '../format.ts'

const description = computed(() => displayTimeZone.value === businessTimeZone
  ? t('description')
  : [t('description'), t('displayZone', { zone: displayTimeZone.value })].join(' '))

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
  if (!data.value) return []
  return [
    { label: 'Input tokens', value: formatNumber(data.value.today_input_tokens), note: t('todayTotal') },
    { label: 'Output tokens', value: formatNumber(data.value.today_output_tokens), note: t('todayTotal') },
    {
      label: t('todayCost'),
      value: data.value.today_cost ? `$${data.value.today_cost}` : data.value.today_finished ? t('unknown') : '—',
      note: data.value.unknown_cost_requests ? t('unknownCosts', { n: formatNumber(data.value.unknown_cost_requests) }) : data.value.today_finished ? t('priced') : t('noFinished'),
    },
  ]
})

const maxRequests = computed(() => Math.max(0, ...(data.value?.request_days.map((item) => item.requests) ?? [])))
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
    const payload = await api<Record<string, unknown>>('/dashboard', { signal })
    if (signal.aborted) return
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
onActivated(() => {
  if (data.value) void load()
})
</script>

<template>
  <div>
    <PageHeader eyebrow="Overview" :title="t('title')" :description="description">
      <template #actions>
        <a v-if="data" class="text-button" href="#/requests?outcome=running" :title="t('runningHint')">{{ t('running') }}{{ data.running == null ? '' : ` ${formatNumber(data.running)}` }}</a>
        <button class="button button--secondary" type="button" @click="load">{{ t('refresh') }}</button>
      </template>
    </PageHeader>

    <p v-if="error" class="form-error" role="alert">{{ errorMessage(error) }}</p>
    <div v-if="loading && !data" class="panel loading-panel">{{ t('loading') }}</div>

    <template v-if="data">
      <section class="metric-grid">
        <article class="metric-card" :title="completionDetails(data)">
          <p>{{ t('today', { n: formatNumber(data.today_running) }) }}</p>
          <strong>{{ formatNumber(data.today_requests) }}</strong>
          <span v-if="!data.today_finished">{{ t('noCompletions') }}</span>
          <span v-else :class="{ 'gw-pages-warning': data.today_success_rate != null && data.today_success_rate < 0.9 }">{{ t('completion', { rate: formatRatio(data.today_success_rate) }) }}<template v-if="data.today_incomplete != null"> · {{ t('incomplete', { n: formatNumber(data.today_incomplete) }) }}</template></span>
        </article>
        <article v-for="metric in metrics" :key="metric.label" class="metric-card">
          <p>{{ metric.label }}</p><strong>{{ metric.value }}</strong><span>{{ metric.note }}</span>
        </article>
      </section>

      <AttentionPanel :dashboard="data" />

      <section class="compact-stats panel">
        <div><span>Providers</span><strong>{{ formatNumber(data.provider_count) }}</strong></div>
        <div><span>{{ t('routes') }}</span><strong>{{ formatNumber(data.enabled_route_count) }}</strong></div>
        <div><span>Model Groups</span><strong>{{ formatNumber(data.model_group_count) }}</strong></div>
        <div><span>{{ t('keys') }}</span><strong>{{ formatNumber(data.downstream_key_count) }}</strong></div>
      </section>

      <section class="dashboard-grid dashboard-grid--three">
        <article class="panel chart-card">
          <header><div><p class="eyebrow">Model groups</p><h2 :title="t('groupHint')">{{ t('groupShare') }}</h2></div></header>
          <div v-if="data.group_share.length" class="rank-list group-share-list">
            <div v-for="item in data.group_share.slice(0, 7)" :key="item.label">
              <span>{{ item.label }}</span><strong>{{ formatRatio(groupTotal ? item.value / groupTotal : null) }}</strong>
              <i><b :style="{ width: `${groupTotal ? (item.value / groupTotal) * 100 : 0}%` }" /></i>
            </div>
          </div>
          <p v-else class="empty-text">{{ t('noGroups') }}</p>
        </article>

        <article class="panel chart-card">
          <header><div><p class="eyebrow">7 days</p><h2>{{ t('traffic') }}</h2></div><span class="legend"><i /> {{ t('requests') }}</span></header>
          <div v-if="maxRequests" class="bar-chart" :aria-label="t('chart')">
            <div v-for="day in data.request_days" :key="day.label" class="bar-chart__item" :title="t('day', { day: day.label, count: formatNumber(day.requests), input: formatNumber(day.input_tokens), output: formatNumber(day.output_tokens) })">
              <span class="bar-chart__value">{{ formatNumber(day.requests) }}</span>
              <div class="bar-chart__track"><i v-if="day.requests" :style="{ height: `${(day.requests / maxRequests) * 100}%` }" /></div>
              <small>{{ day.label.slice(5) }}</small>
            </div>
          </div>
          <p v-else class="empty-text">{{ t('noTraffic') }}</p>
        </article>

        <article class="panel chart-card">
          <header><div><p class="eyebrow">Routes</p><h2>{{ t('routeUsage') }}</h2></div></header>
          <div v-if="data.route_usage.length" class="rank-list">
            <div v-for="(item, index) in data.route_usage.slice(0, 6)" :key="index">
              <span>{{ item.label }}</span><strong>{{ formatNumber(item.value) }}</strong>
              <i><b :style="{ width: `${Math.max(3, (item.value / maxRoute) * 100)}%` }" /></i>
            </div>
          </div>
          <p v-else class="empty-text">{{ t('noRouteUsage') }}</p>
        </article>
      </section>

      <section class="panel">
        <header class="panel-header"><div><p class="eyebrow">Live records</p><h2>{{ t('recent') }}</h2></div><a class="text-button" href="#/requests">{{ t('all') }}</a></header>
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
