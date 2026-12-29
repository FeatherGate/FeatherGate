<script setup lang="ts">
import { routeText as t } from '../i18n/messages/routes.ts'
import { computed, onMounted, ref } from 'vue'
import { api } from '../api.ts'
import PageErrors from '../components/PageErrors.vue'
import PageHeader from '../components/PageHeader.vue'
import SettingHelp from '../components/SettingHelp.vue'
import TableWrap from '../components/TableWrap.vue'
import { useRecords } from '../editor.ts'
import { useRecordTarget } from '../useRecordTarget.ts'
import { useRouteHealth } from '../features/routes/useRouteHealth.ts'
import RouteEditor from '../features/routes/RouteEditor.vue'
import type { updatePayload } from '../features/routes/routeForm.ts'
import RouteIncidents from '../features/routes/RouteIncidents.vue'
import RouteRow from '../features/routes/RouteRow.vue'
import { errorMessage } from '../format.ts'
import { normalizeRoutes } from '../normalize.ts'
import { removeRouteOrModel, saveRoute } from '../features/routes/writes.ts'
import { busy } from '../providerWork.ts'
import type { Route } from '../types.ts'

const { report, error: reportError, loading: readingHealth, refresh, changed, stale } = useRouteHealth()
const error = ref('')
const search = ref('')
const provider = ref('')

const health = computed(() => new Map((report.value?.items ?? []).map((item) => [item.route_id, item])))
const providers = computed(() => [...new Set(routes.value.map((route) => route.provider_name))].sort())
const shown = computed(() => {
  const needle = search.value.trim().toLowerCase()
  return routes.value.filter((route) => (!provider.value || route.provider_name === provider.value)
    && [route.route_alias, route.upstream_model, route.provider_name].some((value) => value.toLowerCase().includes(needle)))
})

const { rows: routes, loading, loadError, load, editing, failures, locked, open, close, discard, submit } = useRecords<Route>('routes', (_, list) => {
  error.value = ''
  return [
    api<unknown>('/routes').then((payload) => list(normalizeRoutes(payload))),
    refresh(),
  ]
})

const { target, missing, follow } = useRecordTarget('route', routes, loading, loadError, () => void load(), query => {
  search.value = query
  provider.value = ''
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
    <PageHeader class="routes-header" eyebrow="Gateway / Routes" title="Routes / Models" :description="t('description')">
      <template #actions>
        <input v-model="search" class="search-input" type="search" :placeholder="t('search')" :aria-label="t('search')">
        <select v-model="provider" class="gw-pricing-provider-filter" :aria-label="t('filter')"><option value="">{{ t('all') }}</option><option v-for="name in providers" :key="name" :value="name">{{ name }}</option></select>
        <button class="button button--small button--secondary" type="button" :disabled="loading || readingHealth" @click="load()">{{ t('refresh') }}</button>
      </template>
    </PageHeader>
    <PageErrors :failures="failures" :load-error="loadError" :error="error" @dismiss="failures.splice($event, 1)" @retry="load()" />
    <p v-if="missing && target" id="route-missing" class="inline-warning target-missing" role="status">{{ t('targetMissing', { id: target.id }) }}</p>
    <p v-if="changed" class="inline-warning ack-error" role="alert">{{ t('ackChanged') }}</p>
    <RouteIncidents :report="report" :error="reportError" :loading="readingHealth" @stale="stale" @revisit="follow" />

    <section class="panel">
      <!-- The table heading and its help buttons are hidden in card view. -->
      <details class="editor-more card-guide">
        <summary>{{ t('cardGuide') }}</summary>
        <p>{{ t('statusHelp') }}</p>
        <p>{{ t('pricesHelp') }}</p>
        <p>{{ t('capabilityHint') }}</p>
      </details>
      <TableWrap>
        <table>
          <thead>
            <tr>
              <th>{{ t('modelHeading') }}</th>
              <th>{{ t('status') }} <SettingHelp :label="t('status')" :text="t('statusHelp')" /></th>
              <th class="gw-num">{{ t('context') }}</th>
              <th>{{ t('prices') }} <SettingHelp :label="t('prices')" :text="t('pricesHelp')" /></th>
              <th>{{ t('capabilities') }} <SettingHelp :label="t('capabilities')" :text="t('capabilityHint')" /></th>
              <th class="align-right">{{ t('actions') }}</th>
            </tr>
          </thead>
          <tbody>
            <RouteRow v-for="route in shown" :key="route.id" :class="{ 'is-target': target?.id === route.id }" :route="route" :health="health.get(route.id)" :locked="locked(route.id)" :busy="busy(route.provider_id)" @edit="open(route)" @remove="remove(route)" />
            <tr v-if="!loading && !loadError && !shown.length"><td colspan="6" class="empty-cell">{{ routes.length ? t('noMatches') : t('empty') }}</td></tr>
            <tr v-if="loading"><td colspan="6" class="empty-cell">{{ t('loading') }}</td></tr>
          </tbody>
        </table>
      </TableWrap>
    </section>

    <RouteEditor v-if="editing?.record" :key="editing.key" :route="editing.record" :saving="editing.saving" :error="editing.error" @close="close" @save="save" @failed="editing.error = errorMessage($event)" />
  </div>
</template>

<style scoped>
.routes-header :deep(.page-actions) { flex-wrap: wrap; }
@media (max-width: 1120px) {
  .routes-header { flex-direction: column; align-items: stretch; grid-template-columns: minmax(0, 1fr); }
  .routes-header :deep(.page-actions) { justify-content: flex-start; }
  .routes-header :deep(.search-input) { flex: 1 1 180px; }
}
.card-guide:not(:has(+ .gw-cards)) { display: none; }
.card-guide p { margin: 8px 0 0; font-size: .82rem; line-height: 1.6; }
th :deep(.setting-help) { vertical-align: middle; margin-block: -6px; }
</style>
