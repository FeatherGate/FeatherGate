<script setup lang="ts">
import { groupText as t } from '../i18n/messages/groups.ts'
import { computed, onMounted, reactive, ref } from 'vue'
import { api, jsonBody } from '../api.ts'
import { revisionHeaders } from '../revisionHeaders.ts'
import FormField from '../components/FormField.vue'
import SettingHelp from '../components/SettingHelp.vue'
import ModalDialog from '../components/ModalDialog.vue'
import PageErrors from '../components/PageErrors.vue'
import PageHeader from '../components/PageHeader.vue'
import StatusPill from '../components/StatusPill.vue'
import { useDirty } from '../dirty.ts'
import { useRecords } from '../editor.ts'
import type { ModelGroup, Route } from '../types.ts'
import { normalizeModelGroups, normalizeRoutes } from '../normalize.ts'

const routes = ref<Route[]>([])
const error = ref('')
const form = reactive({ name: '', enabled: true, route_ids: [] as number[] })
const { dirty, markClean } = useDirty(() => form)

const routeMap = computed(() => new Map(routes.value.map((route) => [route.id, route])))

const { rows: groups, loading, loadError, load, editing, failures, locked, open, close, hold, discard, submit } = useRecords<ModelGroup>('groups', (current, list) => {
  error.value = ''
  return [
    api<unknown>('/model-groups').then((payload) => list(normalizeModelGroups(payload))),
    api<unknown>('/routes').then((payload) => { if (current()) routes.value = normalizeRoutes(payload) }),
  ]
})

function openCreate() {
  Object.assign(form, { name: '', enabled: true, route_ids: [] })
  markClean()
  open(null)
}

function openEdit(group: ModelGroup) {
  Object.assign(form, { name: group.name, enabled: group.enabled, route_ids: group.routes.map((route) => route.id) })
  markClean()
  open(group)
}

const patch = (group: ModelGroup, values: { name: string; enabled: boolean; route_ids: number[] }) => api<unknown>(`/model-groups/${group.id}`, {
  method: 'PATCH', body: jsonBody({ revision: group.revision, public_visible: group.public_visible ?? true, ...values }),
})

// A group revision covers member IDs and order, but not aliases, costs or
// availability. An intervening list may already show fresher member details.
function keepReadMembers(id?: number) {
  const before = groups.value.find(group => group.id === id)
  return (listed: ModelGroup | undefined, saved: ModelGroup) =>
    listed && listed !== before && listed.revision && listed.revision === saved.revision
      ? { ...saved, routes: listed.routes }
      : saved
}

async function save() {
  const group = editing.value?.record
  const merge = keepReadMembers(group?.id)
  const saved = await submit(form.name, () => (group ? patch(group, form) : api<unknown>('/model-groups', { method: 'POST', body: jsonBody(form) })))
  if (!saved) return
  saved.adopt(normalizeModelGroups([saved.answer])[0], merge)
  await load(() => t('saved'))
}

const reorder = (group: ModelGroup, order: () => Route[] | Promise<Route[]>) => hold(group, group.name, 'reorder', async (adopt) => {
  const route_ids = (await order()).map((route) => route.id)
  const merge = keepReadMembers(group.id)
  const saved = await patch(group, { name: group.name, enabled: group.enabled, route_ids })
  adopt(normalizeModelGroups([saved])[0], merge)
  void load(() => t('saved'))
})

function move(group: ModelGroup, index: number, direction: -1 | 1) {
  const target = index + direction
  if (target < 0 || target >= group.routes.length) return
  const ordered = [...group.routes]
  ;[ordered[index], ordered[target]] = [ordered[target], ordered[index]]
  return reorder(group, () => ordered)
}

function suggest(group: ModelGroup) {
  return reorder(group, async () => {
    const result = await api<{ route_ids: number[] }>(`/model-groups/${group.id}/suggest-order`, { method: 'POST', body: jsonBody({}) })
    const current = new Map(group.routes.map((route) => [route.id, route]))
    const routeIds = Array.isArray(result.route_ids) ? result.route_ids : []
    return routeIds.map((id) => current.get(id)).filter((route): route is Route => Boolean(route))
  })
}

function capabilityWarning(group: ModelGroup) {
  const values = group.routes.map((route) => route.capabilities?.tools ?? 'unknown')
  return values.includes('supported') && values.includes('unsupported')
}

async function remove(group: ModelGroup) {
  if (!window.confirm(t('confirmDelete', { name: group.name }))) return
  await discard(group, group.name, () => api(`/model-groups/${group.id}`, {
    method: 'DELETE', headers: revisionHeaders(group.revision, 'Model Group'),
  }))
}

onMounted(() => load())
</script>

<template>
  <div>
    <PageHeader eyebrow="Gateway / Fallback" title="Model Groups" :description="t('description')">
      <template #actions><button class="button button--primary" type="button" @click="openCreate">{{ t('create') }}</button></template>
    </PageHeader>
    <PageErrors :failures="failures" :load-error="loadError" :error="error" @dismiss="failures.splice($event, 1)" @retry="load()" />

    <div class="group-grid">
      <article v-for="group in groups" :key="group.id" class="panel group-card">
        <header>
          <div><p class="eyebrow">PUBLIC MODEL ID</p><h2>{{ group.name }}</h2></div>
          <StatusPill :value="group.enabled" />
        </header>
        <p v-if="group.public_visible === false" class="inline-warning">{{ t('hidden') }}</p>
        <p v-if="capabilityWarning(group)" class="inline-warning">{{ t('capabilityWarning') }}</p>
        <ol class="route-order">
          <li v-for="(route, index) in group.routes" :key="route.id">
            <span class="order-index">{{ index + 1 }}</span>
            <div><strong>{{ route.route_alias }}</strong><small>{{ route.provider_name }}</small></div>
            <StatusPill :value="route.cost_type" />
            <StatusPill :value="route.available ? 'available' : 'unavailable'" />
            <span class="order-buttons"><button type="button" :disabled="index === 0 || locked(group.id)" :aria-label="t('up')" @click="move(group, index, -1)">↑</button><button type="button" :disabled="index === group.routes.length - 1 || locked(group.id)" :aria-label="t('down')" @click="move(group, index, 1)">↓</button></span>
          </li>
          <li v-if="!group.routes.length" class="empty-route">{{ t('emptyRoutes') }}</li>
        </ol>
        <footer>
          <div class="order-action">
            <button class="text-button" type="button" :disabled="locked(group.id)" @click="suggest(group)">{{ t('suggest') }}</button>
            <SettingHelp :label="t('initialOrder')" :text="t('orderHelp')" />
          </div>
          <span />
          <a class="text-button" :href="`#/playground?group=${group.id}`">{{ t('test') }}</a>
          <button class="text-button" type="button" :disabled="locked(group.id)" @click="openEdit(group)">{{ t('edit') }}</button>
          <button class="text-button text-button--danger" type="button" :disabled="locked(group.id)" @click="remove(group)">{{ t('remove') }}</button>
        </footer>
      </article>
      <article v-if="!loading && !loadError && !groups.length" class="panel empty-panel"><strong>{{ t('empty') }}</strong><p>{{ t('emptyHint') }}</p><button class="button button--primary" type="button" @click="openCreate">{{ t('createFirst') }}</button></article>
    </div>

    <ModalDialog v-if="editing" wide :busy="editing.saving" :dirty="dirty" :error="editing.error" :title="editing.record ? t('editTitle', { name: editing.record.name }) : t('create')" @close="close">
      <form id="group-form" class="form-stack editor-form" @submit.prevent="save">
        <fieldset class="form-stack">
          <legend>{{ t('basic') }}</legend>
          <div class="form-grid">
            <FormField :label="t('modelId')" :help="t('modelHelp')" v-slot="control">
              <input v-bind="control" v-model.trim="form.name" required spellcheck="false" placeholder="general-chat" />
            </FormField>
            <FormField toggle :label="t('enable')" :help="t('disabledHint')" v-slot="control">
              <input v-bind="control" v-model="form.enabled" type="checkbox" />
            </FormField>
          </div>
          <p v-if="editing.record?.public_visible === false" class="inline-warning">{{ t('hidden') }}</p>
          <p v-else-if="editing.record && editing.record.name !== form.name" class="inline-warning">{{ t('renamed') }}</p>
        </fieldset>
        <fieldset class="form-stack">
          <legend>{{ t('select') }} <SettingHelp :label="t('select')" :text="t('selectHelp')" /></legend>
          <div class="selection-list">
            <label v-for="route in routes" :key="route.id">
              <input v-model="form.route_ids" type="checkbox" :value="route.id" />
              <span><strong>{{ route.route_alias }}</strong><small>{{ route.provider_name }} · {{ route.upstream_model }}</small></span>
              <StatusPill :value="route.cost_type" />
            </label>
            <p v-if="!routes.length && !loading && !loadError" class="empty-text">{{ t('noRoutes') }}</p>
          </div>
          <div v-if="form.route_ids.length" class="selected-order">
            <p>{{ t('initialOrder') }}</p>
            <ol><li v-for="id in form.route_ids" :key="id">{{ routeMap.get(id)?.route_alias ?? id }}</li></ol>
          </div>
          <p v-else-if="routes.length" class="empty-text">{{ t('noSelection') }}</p>
        </fieldset>
      </form>
      <template #footer><button class="button button--quiet" type="button" @click="close">{{ t('cancel') }}</button><button class="button button--primary" form="group-form" :disabled="editing.saving">{{ editing.saving ? t('saving') : t('save') }}</button></template>
    </ModalDialog>
  </div>
</template>

<style scoped>
.group-card > footer { flex-wrap: wrap; }
.order-action { display: flex; align-items: center; }
.group-card > footer .order-action .text-button { color: var(--accent-dark); font-weight: 600; }
.group-card h2, .route-order li > div, .selection-list span, .selected-order li { overflow-wrap: anywhere; }
</style>
