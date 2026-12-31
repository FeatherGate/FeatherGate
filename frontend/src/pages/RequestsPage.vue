<script setup lang="ts">
import SettingHelp from '../components/SettingHelp.vue'
import { logText as l } from '../i18n/messages/requestFilters.ts'
import { requestsText as t } from '../i18n/messages/requests.ts'
import { displayTimeZone } from '../i18n/time.ts'
import { computed, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { api, ApiError } from '../api.ts'
import { reportRows } from '../reportRows.ts'
import { useLatestRead } from '../useLatestRead.ts'
import PageHeader from '../components/PageHeader.vue'
import TableWrap from '../components/TableWrap.vue'
import { normalizeRequestRecord } from '../diagnostics.ts'
import { emptyFilters, filtersFromHash, preserveDraftTimes, requestHash, requestQuery, type FilterName, type FilterOptions } from '../features/requests/filters.ts'
import RequestDetail from '../features/requests/RequestDetail.vue'
import RequestFilters from '../features/requests/RequestFilters.vue'
import { requestColumns } from '../features/requests/columns.ts'
import { columnSelection as selected } from '../features/requests/columnPreferences.ts'
import ColumnMenu from '../features/requests/ColumnMenu.vue'
import RequestRow from '../features/requests/RequestRow.vue'
import { errorMessage, formatNumber, unwrapItems } from '../format.ts'
import { normalizeModelGroups, normalizeProviders, normalizeRoutes } from '../normalize.ts'
import type { RequestRecord } from '../types.ts'

const pageSize = 30
const pollInterval = 5000
const noOptions: FilterOptions = { keys: [], groups: [], routes: [], providers: [] }

const records = ref<RequestRecord[]>([])
// Size for the longest exact amount on this page, including the dollar sign.
const costChars = computed(() => records.value.reduce((width, r) => Math.max(width, 1 + (r.cost?.length ?? 0)), 0))
const columns = computed(() => requestColumns(selected.value, costChars.value))
const minWidth = computed(() => columns.value.reduce((sum, col) => sum + col.width, 0))
const total = ref<number | null>(null)
const page = ref(1)
const loading = ref(false)
const validationError = shallowRef<unknown>()
const readError = shallowRef<unknown>()
const error = computed(() => [validationError.value, readError.value].filter(Boolean).map(errorMessage).join(' · '))
const options = ref(noOptions)
const optionsUnavailable = ref(false)
const detail = ref<RequestRecord | null>(null)
const filters = reactive(filtersFromHash(window.location.hash))
const applied = ref({ ...emptyFilters })
watch(displayTimeZone, (_, oldZone) => preserveDraftTimes(filters, oldZone), { flush: 'sync' })
const pageCount = computed(() => Math.max(1, Math.ceil((total.value ?? 0) / pageSize)))
let poll: number | undefined
let shownQuery = ''
const read = useLatestRead()
const optionsRead = useLatestRead()
let polling = false
let pollState: 'ready' | 'retry' | 'stopped' = 'stopped'

const isRecord = (item: unknown): item is Record<string, unknown> => item !== null && typeof item === 'object' && !Array.isArray(item)

function clearResults() {
  readError.value = undefined
  pollState = 'stopped'
  records.value = []
  detail.value = null
  total.value = null
}

function cancelRead() {
  read.cancel()
  loading.value = false
  polling = false
}

function schedulePoll() {
  window.clearTimeout(poll)
  if (!document.hidden && pollState !== 'stopped') poll = window.setTimeout(pollNow, pollInterval)
}

function pollNow() {
  if (!document.hidden && !loading.value && pollState !== 'stopped') void refresh(true)
}

function visibilityChanged() {
  window.clearTimeout(poll)
  if (document.hidden) {
    if (polling) cancelRead()
  } else pollNow()
}

// A manual read supersedes even a hung poll. Only the latest answer may arm
// another timer, and only for the query already displayed, never the draft.
async function refresh(automatic = false) {
  window.clearTimeout(poll)
  const signal = read.start()
  polling = automatic
  loading.value = true
  if (!automatic) readError.value = undefined
  try {
    const payload = await api<{ items: unknown[]; total?: number }>(`/requests?${shownQuery}`, { signal })
    if (signal.aborted) return
    records.value = unwrapItems<unknown>(payload).filter(isRecord).map(normalizeRequestRecord)
    readError.value = undefined
    // Keep the dialog mounted. If the row left this page, retain its last
    // snapshot rather than following a different request at the same index.
    const selected = detail.value
    if (selected?.id) detail.value = records.value.find(row => row.id === selected.id) ?? selected
    total.value = typeof payload.total === 'number' ? payload.total : records.value.length
    pollState = records.value.some(({ state }) => state === 'running') ? 'ready' : 'stopped'
  } catch (reason) {
    if (signal.aborted) return
    readError.value = reason
    // Retry transient errors once for a previously running row. Persistent
    // errors, rejected filters and empty views wait for an explicit refresh.
    const transient = reason instanceof TypeError || (reason instanceof ApiError && reason.status >= 500)
    pollState = transient && pollState === 'ready' ? 'retry' : 'stopped'
  } finally {
    if (!signal.aborted) {
      loading.value = false
      polling = false
      schedulePoll()
    }
  }
}

function load(next = applied.value, writeHash = false, targetPage = page.value) {
  let params: URLSearchParams
  try {
    params = requestQuery(next, targetPage, pageSize)
    // Refresh submits the draft too. A changed filter must start on the first page.
    if (writeHash && targetPage > 1 && params.toString() !== shownQuery) {
      targetPage = 1
      params.set('offset', '0')
    }
    if (writeHash) window.history.replaceState(window.history.state, '', requestHash(params))
  } catch (reason) {
    validationError.value = reason
    if (!writeHash) {
      // A broken incoming link must not retain a previous view.
      cancelRead()
      window.clearTimeout(poll)
      clearResults()
      applied.value = { ...emptyFilters }
      page.value = 1
      shownQuery = ''
    } else if (loading.value && total.value !== null && !polling) {
      // Drop a pending manual refresh of the old view, but keep that
      // view's running rows up to date and preserve the validation message.
      cancelRead()
      schedulePoll()
    }
    return
  }
  const query = params.toString()
  if (query !== shownQuery) {
    clearResults()
    shownQuery = query
  }
  validationError.value = undefined
  page.value = targetPage
  applied.value = { ...next, from: params.get('from') ?? '', to: params.get('to') ?? '', distinct_names: params.get('distinct_names') ?? '' }
  void refresh()
}

async function loadOptions() {
  const signal = optionsRead.start()
  const readChoices = (path: string) => api<unknown>(path, { signal }).then(data => reportRows(data))
  const responses = await Promise.allSettled([
    readChoices('/keys').then(data => data.map(item => ({ id: Number(item.id ?? 0), name: String(item.name ?? '') }))),
    readChoices('/model-groups').then(data => normalizeModelGroups(data).map(({ id, name }) => ({ id, name }))),
    readChoices('/routes').then(data => normalizeRoutes(data).map(({ id, route_alias }) => ({ id, name: route_alias }))),
    readChoices('/providers').then(data => normalizeProviders(data).map(({ id, name }) => ({ id, name }))),
  ])
  if (signal.aborted) return
  // Keep the other choices usable if one list fails. Historical IDs are still
  // valid filters even when there is no longer a matching name.
  const fields = ['keys', 'groups', 'routes', 'providers'] as const
  const next = { ...options.value }
  responses.forEach((result, index) => {
    if (result.status === 'fulfilled') next[fields[index]] = result.value
  })
  options.value = next
  optionsUnavailable.value = responses.some(result => result.status === 'rejected')
}

function showPage(next: number) {
  load(applied.value, false, next)
}

function applyFilters() {
  load(filters, true, 1)
}

function removeFilter(name: FilterName) {
  // Removing one applied condition must not submit unrelated drafts.
  filters[name] = ''
  if (name === 'from' || name === 'to') filters[name === 'from' ? 'fromInvalidZone' : 'toInvalidZone'] = ''
  if (name === 'to') filters.end_exclusive = ''
  if (!filters.route_alias && !filters.provider_name) filters.distinct_names = ''
  load({ ...applied.value, [name]: '', ...(name === 'to' ? { end_exclusive: '' } : {}) }, true, 1)
}

function resetFilters() {
  Object.assign(filters, emptyFilters)
  applyFilters()
}

function followHash() {
  if (!/^#\/?requests(?:\?|$)/.test(window.location.hash)) return
  Object.assign(filters, filtersFromHash(window.location.hash))
  load(filters, false, 1)
}

onMounted(() => {
  window.addEventListener('hashchange', followHash)
  document.addEventListener('visibilitychange', visibilityChanged)
  load(filters)
  void loadOptions()
})
onBeforeUnmount(() => {
  window.removeEventListener('hashchange', followHash)
  document.removeEventListener('visibilitychange', visibilityChanged)
  window.clearTimeout(poll)
})
</script>

<template>
  <div>
    <PageHeader :title="t('title')">
      <template #actions>
        <ColumnMenu />
        <button class="button button--secondary" type="button" @click="load(filters, true)">{{ t('refresh') }}</button>
      </template>
    </PageHeader>

    <RequestFilters :filters="filters" :applied="applied" :options="options" :unavailable="optionsUnavailable" @retry="loadOptions" @apply="applyFilters" @reset="resetFilters" @remove="removeFilter" />

    <p v-if="error" class="form-error" role="alert">{{ error }}</p>
    <section class="panel gw-pages-requests">
      <details class="editor-more log-guide">
        <summary>{{ l('guide') }}</summary>
        <p>{{ t('timingHelp') }}</p>
        <p>{{ t('cacheNote') }}</p>
        <p>{{ l('fallbackHelp') }}</p>
      </details>
      <TableWrap scroll-on-desktop>
        <table :style="{ '--log-min-width': minWidth + 'px' }">
          <thead>
            <tr>
              <th v-for="col in columns" :key="col.id" scope="col" :data-column="col.id"
                :class="{ 'gw-num': col.numeric, 'align-right': col.id === 'details' }"
                :style="{ width: col.flexible ? undefined : col.width + 'px' }">
                {{ col.label }}<SettingHelp v-if="col.help" :label="col.label" :text="col.help" />
              </th>
            </tr>
          </thead>
          <tbody>
            <RequestRow v-for="record in records" :key="record.id" :request="record" :selected="selected" :columns="columns" @open="detail = record" />
            <tr v-if="!loading && !records.length && !error"><td :colspan="columns.length" class="empty-cell">{{ t('empty') }}</td></tr>
            <tr v-if="loading"><td :colspan="columns.length" class="empty-cell">{{ t('loading') }}</td></tr>
          </tbody>
        </table>
      </TableWrap>
      <footer class="pagination">
        <span v-if="total == null">{{ t('page', { page }) }}</span>
        <span v-else-if="page > pageCount">{{ t('pageTotal', { total: formatNumber(total), page }) }}</span>
        <span v-else>{{ t('pages', { total: formatNumber(total), page, count: formatNumber(pageCount) }) }}</span>
        <div>
          <button class="button button--small button--quiet" type="button" :disabled="page <= 1" @click="showPage(page - 1)">{{ t('previous') }}</button>
          <button class="button button--small button--quiet" type="button" :disabled="page >= pageCount" @click="showPage(page + 1)">{{ t('next') }}</button>
        </div>
      </footer>
    </section>

    <RequestDetail v-if="detail" :request="detail" :snapshot="!records.includes(detail)" @close="detail = null" />
  </div>
</template>

<style scoped>
.log-guide:not(:has(+ .gw-cards)) { display: none; }
.log-guide p { margin: 8px 0 0; font-size: 14px; line-height: 1.55; }
th :deep(.setting-help) { vertical-align: middle; margin-block: -6px; }
.pagination { flex-wrap: wrap; gap: 8px; }
</style>
