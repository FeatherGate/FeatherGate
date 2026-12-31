<script setup lang="ts">
import { selectedZoneName } from '../i18n/time.ts'
import { providerText as t } from '../i18n/messages/providers.ts'
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { api, jsonBody } from '../api.ts'
import { revisionHeaders } from '../revisionHeaders.ts'
import { useRecordTarget } from '../useRecordTarget.ts'
import { useKeyDestination } from '../useKeyDestination.ts'
import SettingHelp from '../components/SettingHelp.vue'
import FormField from '../components/FormField.vue'
import ModalDialog from '../components/ModalDialog.vue'
import PageErrors from '../components/PageErrors.vue'
import PageHeader from '../components/PageHeader.vue'
import TableWrap from '../components/TableWrap.vue'
import StatusPill from '../components/StatusPill.vue'
import { useDirty } from '../dirty.ts'
import { EVERY, useRecords } from '../editor.ts'
import EnableModelDialog from '../features/providers/EnableModelDialog.vue'
import ModelsDialog from '../features/providers/ModelsDialog.vue'
import CleanupDialog from '../features/providers/CleanupDialog.vue'
import { useModelCatalog, useProviderNotice } from '../features/providers/catalog.ts'
import { useCleanup } from '../features/providers/cleanup.ts'
import { nextProviderSync, shortened, syncError } from '../features/providers/sync.ts'
import type { Provider, Protocol, Route } from '../types.ts'
import { noticeRef, noticeText } from '../i18n/notice.ts'
import { errorMessage, errorNotice, formatClock, formatDate } from '../format.ts'
import { normalizeProviders, normalizeRoutes } from '../normalize.ts'
import { busy, rereadModels, running, withProviders } from '../providerWork.ts'
import { findUpstreamPreset, matchUpstreamPreset, upstreamPresets, type UpstreamPresetID } from '../upstreamPresets.ts'

// Until they are read, or if they cannot be, only the gateway knows which aliases are taken.
const routes = ref<Route[] | null>(null)
const error = noticeRef()
const { text: notice, show: showNotice } = useProviderNotice()
const { rows: providers, loading, loadError, load, editing, failures, locked, open, close, discard, submit } = useRecords<Provider>('providers', (current, list) => {
  error.value = ''
  routes.value = null
  return [
    api<unknown>('/providers').then((payload) => list(normalizeProviders(payload))),
    api<unknown>('/routes').then((payload) => { if (current()) routes.value = normalizeRoutes(payload) }),
  ]
})

const { target, missing } = useRecordTarget('provider', providers, loading, loadError, () => void load())

let left = false
onBeforeUnmount(() => { left = true })

const cleanupOpen = ref(false)
const catalog = useModelCatalog({ providers, routes, load, error, failures, fail, cleanupOpen })
const cleanup = useCleanup({ catalog, load, cleanupOpen, showNotice, failures })
const { openModels, enableFailures, enabling, enablingBlock, modelLoading, modelLocked, detailProbeWarning, retryEnabling, closeEnabling, enableModel } = catalog
const { openCleanup, cleanupSaving } = cleanup

const urlPreset = ref<UpstreamPresetID>('custom')
const form = reactive({ name: '', protocol: 'openai' as Protocol, base_url: '', api_key: '', model: '', note: '', auto_sync: true, model_owner: '' })
const keyWarning = useKeyDestination(form)
const { dirty, markClean } = useDirty(() => form)
// The gateway refuses to use a stored key for another server.
const needsKey = computed(() => {
  const stored = editing.value?.record
  if (!stored) return true
  if (!stored.api_key_masked || !URL.canParse(form.base_url) || !URL.canParse(stored.base_url)) return false
  return new URL(form.base_url).origin !== new URL(stored.base_url).origin
})
const readyCount = computed(() => providers.value.filter((provider) => provider.status === 'ready').length)
const failedCount = computed(() => providers.value.filter(syncError).length)

function openCreate() {
  Object.assign(form, { name: '', protocol: 'openai', base_url: '', api_key: '', model: '', note: '', auto_sync: true, model_owner: '' })
  urlPreset.value = 'custom'
  markClean()
  open(null)
}

function openEdit(provider: Provider) {
  Object.assign(form, {
    name: provider.name,
    protocol: provider.protocol,
    base_url: provider.base_url,
    api_key: '',
    model: '',
    note: provider.note ?? '',
    auto_sync: provider.auto_sync,
    model_owner: provider.model_owner ?? '',
  })
  urlPreset.value = matchUpstreamPreset(provider.base_url, provider.protocol)
  markClean()
  open(provider)
}

function applyURLPreset() {
  const preset = findUpstreamPreset(urlPreset.value)
  if (!preset) return
  form.base_url = preset.url
  form.protocol = preset.protocol
}

// A page that was left can tell nothing any more; the one open by then does.
function fail(what: () => string, reason: unknown) {
  const detail = errorNotice(reason)
  if (left) failures.value.push(() => t('failure', { action: what(), reason: noticeText(detail) }))
  else error.value = detail
}

async function save() {
  const provider = editing.value?.record
  showNotice()
  const body: Record<string, unknown> = { ...form }
  const initialModel = !provider ? form.model.trim() : ''
  if (!form.api_key) delete body.api_key
  if (!initialModel) delete body.model
  const saved = await submit(form.name, async () => (provider
    ? { provider: await api<Provider>(`/providers/${provider.id}`, { method: 'PATCH', body: jsonBody({ revision: provider.revision, ...body }) }) }
    : api<{ provider?: Provider; models?: unknown[]; sync_error?: string }>('/providers', { method: 'POST', body: jsonBody(body) })))
  if (!saved) return
  if (saved.wasOpen) form.api_key = ''
  const { answer } = saved
  saved.adopt(normalizeProviders({ items: [answer.provider ?? null] })[0], (row, stored) => {
    if (!row) return stored
    // The answer to a change does not know better what the provider counts. Of the last sync, the later one counts.
    const { model_count, route_count, last_sync_at, next_sync_at, last_sync_error } = row
    const synced = (item: Provider) => Date.parse(String(item.last_sync_at ?? '')) || 0
    return { ...stored, ...(provider && { model_count, route_count }), ...(synced(row) > synced(stored) && { last_sync_at, next_sync_at, last_sync_error }) }
  })
  if ('sync_error' in answer && answer.sync_error) {
    const reason = answer.sync_error
    showNotice(() => t(initialModel ? 'discoveryFailedManual' : 'discoveryFailed', { reason }))
  }
  // Creating a provider ends with a search for its models.
  await Promise.all([rereadModels(provider || !answer.provider ? [] : [answer.provider.id]), load(() => t('saved'))])
}

// A failed discovery answers with an error but is also recorded on the provider, where the row and
// the model dialog show it. Only failures that were not recorded become a page error.
async function sync(provider: Provider) {
  error.value = ''
  await withProviders([provider.id], 'sync', async ({ write, refresh }) => {
    const failure = await write(() => api(`/providers/${provider.id}/sync`, { method: 'POST', body: jsonBody({}) }).then(() => null, (reason: unknown) => ({ reason })))
    await refresh(load)
    const fresh = providers.value.find((item) => item.id === provider.id) ?? provider
    const recorded = fresh.last_sync_at !== provider.last_sync_at && syncError(fresh)
    if (failure && !recorded) {
      const name = provider.name
      fail(() => t('syncFailure', { name }), failure.reason)
    }
  })
}

async function remove(provider: Provider) {
  if (!window.confirm(t('deletePrompt', { name: provider.name }))) return
  await withProviders([provider.id], 'delete', ({ write }) => discard(provider, provider.name, () => write(
    () => api(`/providers/${provider.id}?confirm=true`, { method: 'DELETE', headers: revisionHeaders(provider.revision, 'Provider') }),
    { removes: () => (rows) => rows.filter((row) => row.provider_id !== provider.id) },
  )))
}

onMounted(() => load())
</script>

<template>
  <div>
    <PageHeader :title="t('title')">
      <template #actions>
        <button class="button button--secondary" type="button" :disabled="running.size > 0 || cleanupSaving" @click="openCleanup()">{{ t('cleanup') }}</button>
        <button class="button button--primary" type="button" @click="openCreate">{{ t('add') }}</button>
      </template>
    </PageHeader>

    <section class="summary-strip">
      <div><span>{{ t('total') }}</span><strong>{{ providers.length }}</strong></div>
      <div><span>{{ t('ready') }}</span><strong>{{ readyCount }}</strong></div>
      <div><span>{{ t('daily') }}</span><strong>{{ providers.filter((item) => item.auto_sync).length }}</strong></div>
      <div v-if="failedCount" class="gw-pages-danger"><span>{{ t('syncFailed') }}</span><strong>{{ failedCount }}</strong></div>
    </section>

    <PageErrors :failures="failures" :load-error="loadError" :error="error" @dismiss="failures.splice($event, 1)" @retry="load()" />
    <PageErrors :failures="enableFailures" load-error="" error="" @dismiss="enableFailures.splice($event, 1)" />
    <p v-if="missing && target" id="provider-missing" class="inline-warning target-missing" role="status">{{ t('targetMissing', { id: target.id }) }}</p>
    <p v-if="notice" class="inline-warning" role="status">{{ notice }}</p>
    <p v-if="running.has(EVERY)" class="inline-warning" role="status">{{ t(running.get(EVERY) === 'import' ? 'importing' : 'syncingAll') }}</p>
    <section class="panel">
      <TableWrap>
        <table>
          <thead><tr><th>{{ t('name') }}</th><th>{{ t('address') }}</th><th>{{ t('credentials') }}</th><th>{{ t('modelRoutes') }}</th><th>{{ t('sync') }}</th><th class="align-right">{{ t('actions') }}</th></tr></thead>
          <tbody>
            <tr v-for="provider in providers" :key="provider.id" :id="`provider-${provider.id}`" :class="{ 'is-target': target?.id === provider.id }">
              <td><strong>{{ provider.name }}</strong><small v-if="provider.model_owner" class="table-subline">{{ t('owner') }}<code>{{ provider.model_owner }}</code></small><small v-if="provider.note" class="table-subline">{{ provider.note }}</small></td>
              <td><StatusPill :value="provider.protocol" :label="provider.protocol" /><small class="table-subline mono clip">{{ provider.base_url }}</small></td>
              <td><StatusPill :value="provider.status" /><small class="table-subline mono">{{ provider.api_key_masked || t('notConfigured') }}</small></td>
              <td>{{ provider.model_count ?? 0 }} / {{ provider.route_count ?? 0 }}</td>
              <td>
                <span :class="{ 'gw-pages-danger': syncError(provider) }">{{ syncError(provider) ? t('lastFailed', { time: formatDate(provider.last_sync_at) }) : formatDate(provider.last_sync_at) }}</span>
                <small v-if="syncError(provider)" class="table-subline gw-pages-danger gw-pages-sync-error" :title="provider.last_sync_error">{{ shortened(syncError(provider)) }}</small>
                <small v-if="provider.auto_sync" class="table-subline">{{ t('next', { time: formatDate(nextProviderSync(provider.next_sync_at)) }) }}</small>
              </td>
              <td class="align-right row-actions">
                <button class="text-button" type="button" @click="openModels(provider)">{{ t('models') }}</button>
                <button class="text-button" type="button" :disabled="busy(provider.id)" @click="sync(provider)">{{ running.get(provider.id) === 'sync' ? t('syncing') : t('sync') }}</button>
                <button class="text-button" type="button" :disabled="locked(provider.id)" @click="openEdit(provider)">{{ t('edit') }}</button>
                <button class="text-button text-button--danger" type="button" :disabled="locked(provider.id) || busy(provider.id)" @click="remove(provider)">{{ t('delete') }}</button>
              </td>
            </tr>
            <tr v-if="!loading && !loadError && !providers.length"><td colspan="6" class="empty-cell">{{ t('empty') }}</td></tr>
            <tr v-if="loading"><td colspan="6" class="empty-cell">{{ t('loading') }}</td></tr>
          </tbody>
        </table>
      </TableWrap>
    </section>

    <ModalDialog v-if="editing" :busy="editing.saving" :dirty="dirty" :error="editing.error" :title="editing.record ? t('editTitle') : t('add')" @close="close">
      <form id="provider-form" class="form-stack editor-form" autocomplete="off" @submit.prevent="save">
        <fieldset class="form-stack">
          <legend>{{ t('connection') }} <SettingHelp :label="t('connection')" :text="t('connectionHelp')" /></legend>
          <div class="form-grid">
            <FormField :label="t('name')" v-slot="control">
              <input v-bind="control" v-model.trim="form.name" required :placeholder="t('nameHint')" />
            </FormField>
            <FormField :label="t('preset')" v-slot="control">
              <select v-bind="control" v-model="urlPreset" @change="applyURLPreset">
                <option value="custom">{{ t('custom') }}</option>
                <option v-for="preset in upstreamPresets" :key="preset.id" :value="preset.id">{{ preset.label }}</option>
              </select>
            </FormField>
          </div>
          <div class="form-grid">
            <FormField :label="t('protocol')" v-slot="control">
              <select v-bind="control" v-model="form.protocol" @change="urlPreset = 'custom'">
                <option value="openai">OpenAI-compatible</option>
                <option value="anthropic">Anthropic</option>
                <option value="gemini">Gemini</option>
              </select>
            </FormField>
            <FormField label="Base URL" v-slot="control">
              <input v-bind="control" v-model.trim="form.base_url" required type="url" spellcheck="false" placeholder="https://api.example.com/v1" @input="urlPreset = 'custom'" />
            </FormField>
          </div>
          <FormField :label="!editing.record?.api_key_masked ? 'API Key' : needsKey ? t('reenterKey') : t('replaceKey')" :help="t('keyHelp')" v-slot="control">
            <input v-bind="control" v-model="form.api_key" :required="needsKey" type="password" autocomplete="new-password" spellcheck="false" :placeholder="t('keyHint')" />
          </FormField>
          <p v-if="keyWarning" class="inline-warning" role="status">{{ keyWarning }}</p>
          <p v-else-if="editing.record && needsKey" class="inline-warning" role="status">{{ t('serverChanged') }}</p>
        </fieldset>
        <fieldset class="form-stack">
          <legend>{{ t('discovery') }} <SettingHelp v-if="!editing.record" :label="t('discovery')" :text="t('discoveryHelp')" /></legend>
          <div :class="{ 'form-grid': !editing.record }">
            <FormField v-if="!editing.record" :label="t('modelName')" v-slot="control">
              <input v-bind="control" v-model.trim="form.model" spellcheck="false" :placeholder="t('modelExample')" />
            </FormField>
            <FormField :label="t('ownerFilter')" :help="t('ownerRule')" v-slot="control">
              <input v-bind="control" v-model.trim="form.model_owner" maxlength="64" spellcheck="false" :placeholder="t('ownerHint')" />
            </FormField>
          </div>
          <p v-if="form.model_owner && form.protocol !== 'openai'" class="inline-warning" role="status">{{ t('ownerUnsupported') }}</p>
          <p v-else-if="form.model_owner && editing.record" class="inline-warning" role="status">{{ t('ownerChange') }}</p>
          <FormField toggle :label="t('schedule', { time: formatClock(nextProviderSync(editing.record?.auto_sync ? editing.record.next_sync_at : undefined)), zone: selectedZoneName })" v-slot="control">
            <input v-bind="control" v-model="form.auto_sync" type="checkbox" />
          </FormField>
        </fieldset>
        <FormField :label="t('notes')" v-slot="control">
          <textarea v-bind="control" v-model="form.note" rows="2" :placeholder="t('notesHint')" />
        </FormField>
      </form>
      <template #footer>
        <button class="button button--quiet" type="button" @click="close">{{ t('cancel') }}</button>
        <button class="button button--primary" form="provider-form" :disabled="editing.saving">{{ editing.saving ? t('saving') : t(editing.record ? 'saveChanges' : 'save') }}</button>
      </template>
    </ModalDialog>

    <ModelsDialog :catalog="catalog" @sync="sync" @cleanup="openCleanup" />
    <CleanupDialog :cleanup="cleanup" />
    <EnableModelDialog v-if="enabling?.record" :key="enabling.key" :model="enabling.record" :routes="routes ?? []" :warning="detailProbeWarning" :saving="enabling.saving" :blocked="Boolean(enablingBlock) || modelLoading || busy(enabling.record.provider_id)" :unread="modelLocked(enabling.record.id) && !enabling.saving && !modelLoading && !busy(enabling.record.provider_id)" :error="(enablingBlock?.() ?? '') + enabling.error" @reread="retryEnabling" @close="closeEnabling" @create="enableModel" @failed="enabling.error = errorMessage($event)" />
  </div>
</template>
