<script setup lang="ts">
import { routeText as t } from '../i18n/messages/routes.ts'
import { computed, onMounted, ref } from 'vue'
import { api } from '../api.ts'
import PageErrors from '../components/PageErrors.vue'
import PageHeader from '../components/PageHeader.vue'
import TableWrap from '../components/TableWrap.vue'
import { useRecords } from '../editor.ts'
import type { RouteHealthReport } from '../features/routes/health.ts'
import RouteEditor from '../features/routes/RouteEditor.vue'
import type { updatePayload } from '../features/routes/routeForm.ts'
import RouteIncidents from '../features/routes/RouteIncidents.vue'
import RouteRow from '../features/routes/RouteRow.vue'
import { noticeRef } from '../i18n/notice.ts'
import { errorMessage, errorNotice } from '../format.ts'
import { normalizeRoutes } from '../normalize.ts'
import { removeRouteOrModel, saveRoute } from '../features/routes/writes.ts'
import { busy } from '../providerWork.ts'
import type { Route } from '../types.ts'

const report = ref<RouteHealthReport | null>(null)
const reportError = noticeRef()
const error = ref('')
// Links from other pages, such as a provider's model list, carry the alias to look for.
const search = ref(new URLSearchParams(window.location.hash.split('?')[1] ?? '').get('q') ?? '')
const provider = ref('')

const health = computed(() => new Map((report.value?.items ?? []).map((item) => [item.route_id, item])))
const providers = computed(() => [...new Set(routes.value.map((route) => route.provider_name))].sort())
const shown = computed(() => {
  const needle = search.value.trim().toLowerCase()
  return routes.value.filter((route) => (!provider.value || route.provider_name === provider.value)
    && [route.route_alias, route.upstream_model, route.provider_name].some((value) => value.toLowerCase().includes(needle)))
})

const { rows: routes, loading, loadError, load, editing, failures, locked, open, close, discard, submit } = useRecords<Route>('routes', (current, list) => {
  error.value = reportError.value = ''
  return [
    api<unknown>('/routes').then((payload) => list(normalizeRoutes(payload))),
    // Routes stay usable when only their health cannot be read.
    api<RouteHealthReport>('/route-health').then((answer) => {
      if (current()) report.value = answer
    }, (reason) => {
      if (!current()) return
      report.value = null
      reportError.value = errorNotice(reason)
    }),
  ]
})

async function save(payload: ReturnType<typeof updatePayload>) {
  const route = editing.value?.record
  if (route) await saveRoute(route, payload, { submit, load })
}

async function remove(route: Route) {
  const references = await api<{ affected_groups?: string[] }>(`/routes/${route.id}/references`).catch(() => null)
  const groups = references?.affected_groups?.length ? `\n${t('affectedGroups', { groups: references.affected_groups.join(t('separator')) })}` : ''
  if (!window.confirm(t('deletePrompt', { alias: route.route_alias, groups }))) return
  const asked = await removeRouteOrModel({ route, discard })
  if (!asked) {
    const alias = route.route_alias
    failures.value.push(() => t('busy', { alias }))
  }
}

onMounted(() => load())
</script>

<template>
  <div>
    <PageHeader eyebrow="Gateway / Routes" title="Routes / Models" :description="t('description')">
      <template #actions>
        <input v-model="search" class="search-input" type="search" :placeholder="t('search')" :aria-label="t('search')">
        <select v-model="provider" class="gw-pricing-provider-filter" :aria-label="t('filter')"><option value="">{{ t('all') }}</option><option v-for="name in providers" :key="name" :value="name">{{ name }}</option></select>
      </template>
    </PageHeader>
    <PageErrors :failures="failures" :load-error="loadError" :error="error" @dismiss="failures.splice($event, 1)" @retry="load()" />
    <RouteIncidents :report="report" :error="reportError" :loading="loading" @reload="load()" />

    <section class="panel">
      <TableWrap>
        <table>
          <thead><tr><th>{{ t('modelHeading') }}</th><th>{{ t('status') }}</th><th class="gw-num">{{ t('context') }}</th><th>{{ t('prices') }}</th><th :title="t('capabilityHint')">{{ t('capabilities') }}</th><th class="align-right">{{ t('actions') }}</th></tr></thead>
          <tbody>
            <RouteRow v-for="route in shown" :key="route.id" :route="route" :health="health.get(route.id)" :locked="locked(route.id)" :busy="busy(route.provider_id)" @edit="open(route)" @remove="remove(route)" />
            <tr v-if="!loading && !loadError && !shown.length"><td colspan="6" class="empty-cell">{{ t('noMatches') }}</td></tr>
            <tr v-if="loading"><td colspan="6" class="empty-cell">{{ t('loading') }}</td></tr>
          </tbody>
        </table>
      </TableWrap>
    </section>

    <RouteEditor v-if="editing?.record" :key="editing.key" :route="editing.record" :saving="editing.saving" :error="editing.error" @close="close" @save="save" @failed="editing.error = errorMessage($event)" />
  </div>
</template>
