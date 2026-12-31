<script setup lang="ts">
import { scheduleTime, selectedZoneName } from '../i18n/time.ts'
import { localizedError } from '../i18n/core.ts'
import { keyText as t } from '../i18n/messages/keys.ts'
import { computed, onMounted, reactive, ref } from 'vue'
import { api, jsonBody } from '../api.ts'
import { revisionHeaders } from '../revisionHeaders.ts'
import FormField from '../components/FormField.vue'
import SettingHelp from '../components/SettingHelp.vue'
import ModalDialog from '../components/ModalDialog.vue'
import PageErrors from '../components/PageErrors.vue'
import PageHeader from '../components/PageHeader.vue'
import TableWrap from '../components/TableWrap.vue'
import StatusPill from '../components/StatusPill.vue'
import { useDirty } from '../dirty.ts'
import { useRecords } from '../editor.ts'
import type { DownstreamKey, ForcedReasoningEffort, PublicModel } from '../types.ts'
import { formatDate, unwrapItems } from '../format.ts'
import { normalizeModelGroups, normalizeRoutes } from '../normalize.ts'
import { secretCheck, secretKeeper, voidSecrets } from '../secrets.ts'
import { allowedReasoningModels, checkForcedEfforts, cloneReasoningPolicy, forceableEfforts, reasoningModelMatches, reasoningPolicyModels, reasoningPolicyPayload, reasoningPolicySummary, setReasoningMode } from '../reasoning.ts'

// As the gateway makes them: without these a key cannot be told from another one.
const isKey = (item: Partial<DownstreamKey> | null) => Number.isSafeInteger(item?.id) && item!.id! > 0
  && typeof item?.display_prefix === 'string' && item.display_prefix.length === 12 && typeof item.last4 === 'string' && item.last4.length === 4

const models = ref<PublicModel[]>([])
// Unless they were read with the keys shown, nothing is known for sure about the models a key names,
// and what it stores must be left alone.
const modelsRead = ref(false)
const modelsUnknown = computed(() => !modelsRead.value && (!loading.value || !models.value.length))
const { rows: keys, loading, loadError, load, editing, failures, locked, open, close, hold, discard, submit } = useRecords<DownstreamKey>('keys', (current, list) => {
  modelsRead.value = false
  const checkSecrets = secretCheck()
  const listed = api<unknown>('/keys').then((payload) => {
    // Anything else would read as if a key were gone, and take a new one off the screen.
    const items = (payload as { items?: unknown } | null)?.items
    if (!Array.isArray(items) || !items.every(isKey)) throw localizedError(() => t('incomplete'))
    checkSecrets(items)
    list(items)
  })
  const offered = Promise.all([api<unknown>('/routes'), api<unknown>('/model-groups'), api<unknown>('/keys/reasoning-models')]).then(([routePayload, groupPayload, catalogPayload]) => {
    if (!current()) return
    const catalog = new Map(unwrapItems<PublicModel>(catalogPayload).map((model) => [model.id, model]))
    const groups = normalizeModelGroups(groupPayload)
    const routes = normalizeRoutes(routePayload)
    models.value = [
      ...groups.filter((group) => group.enabled && group.public_visible).map((group) => ({ id: group.name, kind: 'group' as const })),
      ...routes.filter((route) => route.enabled && route.public_visible).map((route) => ({ id: route.route_alias, kind: 'route' as const })),
    ].flatMap((model) => (catalog.has(model.id) ? [{ ...model, ...catalog.get(model.id) }] : []))
    modelsRead.value = true
  })
  return [listed, offered]
})
const form = reactive({
  name: '', enabled: true, permission_mode: 'all' as 'all' | 'selected', allowed_models: [] as string[],
  rpm_limit: '', daily_limit: '', save_content: false, retention_mode: '7', custom_retention_days: '',
  reasoning_policy: cloneReasoningPolicy(),
})
const { dirty, markClean } = useDirty(() => ({
  ...form,
  // Hidden fields remember their last value, which is not saved.
  allowed_models: form.permission_mode === 'selected' && form.allowed_models,
  retention_mode: form.save_content && form.retention_mode,
  custom_retention_days: form.save_content && form.retention_mode === 'custom' && form.custom_retention_days,
}), ['allowed_models'])
// Models the key may use that are not offered above. They stay listed after being unchecked.
const unlistedPermissions = computed(() => {
  const listed = new Set(models.value.map((model) => model.id))
  return [...new Set([...(editing.value?.record?.allowed_models ?? []), ...form.allowed_models])].filter((id) => !listed.has(id))
})
const addingModels = ref(false)
const candidateSearch = ref('')
const configuredSearch = ref('')
const selectedReasoningModels = ref<string[]>([])
const permittedModels = computed(() => allowedReasoningModels(models.value, form.permission_mode, form.allowed_models))
const unconfiguredModels = computed(() => permittedModels.value.filter(model => !hasModelReasoning(model.id)))
const candidateModels = computed(() => unconfiguredModels.value.filter(model => reasoningModelMatches(model.id, candidateSearch.value)))
const selectedCandidates = computed(() => unconfiguredModels.value.filter(model => selectedReasoningModels.value.includes(model.id)))
const policyModels = computed(() => reasoningPolicyModels(models.value, form.reasoning_policy, form.permission_mode, form.allowed_models))
const configuredModels = computed(() => policyModels.value.filter(model => reasoningModelMatches(model.id, configuredSearch.value)))

function openAddModels() {
  candidateSearch.value = ''
  selectedReasoningModels.value = []
  addingModels.value = true
}

function hasModelReasoning(model: string) { return Object.hasOwn(form.reasoning_policy.models ?? {}, model) }

function addModelSettings() {
  const additions = Object.fromEntries(selectedCandidates.value.map(model => [model.id, { mode: 'follow' as const }]))
  form.reasoning_policy.models = { ...form.reasoning_policy.models, ...additions }
  selectedReasoningModels.value = []
  addingModels.value = false
}

function removeModelSetting(model: string) {
  form.reasoning_policy.models = Object.fromEntries(Object.entries(form.reasoning_policy.models ?? {}).filter(([id]) => id !== model))
}

function setModelEffort(model: string, effort: string) {
  if (!hasModelReasoning(model)) return
  if (effort === 'follow') form.reasoning_policy.models![model] = { mode: 'follow' }
  else if (forceableEfforts(models.value, model).includes(effort as ForcedReasoningEffort)) form.reasoning_policy.models![model] = { mode: 'force', effort: effort as ForcedReasoningEffort }
}

function restoreDefaultFollow() { setReasoningMode(form.reasoning_policy.default, 'follow') }

function resetReasoningEditor() {
  addingModels.value = false
  candidateSearch.value = ''
  configuredSearch.value = ''
  selectedReasoningModels.value = []
}

function openCreate() {
  resetReasoningEditor()
  Object.assign(form, { name: '', enabled: true, permission_mode: 'all', allowed_models: [], rpm_limit: '', daily_limit: '', save_content: false, retention_mode: '7', custom_retention_days: '', reasoning_policy: cloneReasoningPolicy() })
  markClean()
  open(null)
}

function openEdit(key: DownstreamKey) {
  resetReasoningEditor()
  const retention = key.content_retention_days
  Object.assign(form, {
    name: key.name,
    enabled: key.enabled,
    permission_mode: key.permission_mode,
    allowed_models: [...(key.allowed_models ?? [])],
    reasoning_policy: cloneReasoningPolicy(key.reasoning_policy),
    rpm_limit: key.rpm_limit ?? '',
    daily_limit: key.daily_limit ?? '',
    save_content: key.save_content,
    retention_mode: retention == null ? 'forever' : ['1', '3', '7', '30', '90'].includes(String(retention)) ? String(retention) : 'custom',
    custom_retention_days: retention && ![1, 3, 7, 30, 90].includes(retention) ? String(retention) : '',
  })
  markClean()
  open(key)
}

function retentionDays() {
  if (!form.save_content) return null
  if (form.retention_mode === 'forever') return null
  if (form.retention_mode === 'custom') return Number(form.custom_retention_days)
  return Number(form.retention_mode)
}

function optionalLimit(value: string | number) {
  return value === '' ? null : Number(value)
}

async function save() {
  const key = editing.value?.record
  const keepSecret = secretKeeper()
  const saved = await submit(form.name, async () => {
    const reasoningPolicy = reasoningPolicyPayload(form.reasoning_policy)
    // The gateway checks this as well, and knows the models.
    if (modelsRead.value) checkForcedEfforts(reasoningPolicy, models.value, form.permission_mode, form.allowed_models)
    const body = {
      name: form.name,
      enabled: form.enabled,
      permission_mode: form.permission_mode,
      allowed_models: form.permission_mode === 'selected' ? form.allowed_models : [],
      reasoning_policy: reasoningPolicy,
      rpm_limit: optionalLimit(form.rpm_limit),
      daily_limit: optionalLimit(form.daily_limit),
      save_content: form.save_content,
      content_retention_days: retentionDays(),
    }
    if (key) return { key: await api<DownstreamKey>(`/keys/${key.id}`, { method: 'PATCH', body: jsonBody({ revision: key.revision, ...body }) }) }
    return api<{ key: DownstreamKey; secret: string }>('/keys', { method: 'POST', body: jsonBody(body) })
  })
  if (!saved) return
  const { answer } = saved
  if ('secret' in answer) keepSecret(answer.key.id, `API Key · ${answer.key.name}`, answer.secret)
  saved.adopt(answer.key)
  await load(() => t('saved'))
}

async function rotate(key: DownstreamKey) {
  if (!window.confirm(t('confirmRotate', { name: key.name }))) return
  const keepSecret = secretKeeper()
  await hold(key, key.name, 'rotate', async (adopt) => {
    const answer = await api<{ key: DownstreamKey; secret: string }>(`/keys/${key.id}/rotate`, {
      method: 'POST', headers: revisionHeaders(key.revision, 'Key', 'rotate'), body: jsonBody({}),
    })
    keepSecret(key.id, t('rotatedTitle', { name: answer.key.name }), answer.secret, true)
    adopt(answer.key)
    void load(() => t('rotated'))
  })
}

async function remove(key: DownstreamKey) {
  if (!window.confirm(t('confirmDelete', { name: key.name }))) return
  await discard(key, key.name, async () => {
    await api(`/keys/${key.id}`, { method: 'DELETE', headers: revisionHeaders(key.revision, 'Key') })
    voidSecrets(key.id)
  })
}

onMounted(() => load())
</script>

<template>
  <div>
    <PageHeader :title="t('title')">
      <template #actions><button class="button button--primary" type="button" @click="openCreate">{{ t('create') }}</button></template>
    </PageHeader>
    <PageErrors :failures="failures" :load-error="loadError" error="" @dismiss="failures.splice($event, 1)" @retry="load()" />
    <section class="panel">
      <TableWrap><table>
        <thead><tr><th>{{ t('nameKey') }}</th><th>{{ t('status') }}</th><th>{{ t('permissions') }}</th><th>{{ t('limits') }}</th><th>{{ t('logging') }}</th><th>{{ t('lastUsed') }}</th><th class="align-right">{{ t('actions') }}</th></tr></thead>
        <tbody>
          <tr v-for="key in keys" :key="key.id">
            <td><strong>{{ key.name }}</strong><small class="table-subline mono">{{ key.masked_key || `${key.display_prefix || 'sk-gw-'}…${key.last4 || ''}` }}</small></td><td><StatusPill :value="key.enabled" /></td>
            <td>{{ key.permission_mode === 'all' ? t('allModels') : t('modelCount', { count: key.allowed_models?.length ?? 0 }) }}<small class="table-subline">{{ t('thinkingSummary', { summary: reasoningPolicySummary(key.reasoning_policy) }) }}</small></td>
            <td><span>RPM {{ key.rpm_limit ?? t('unlimited') }}</span><small class="table-subline">{{ t('daily', { limit: key.daily_limit ?? t('unlimited') }) }}</small></td>
            <td :class="{ muted: !key.save_content }">{{ !key.save_content ? t('noLogging') : key.content_retention_days == null ? t('foreverSaved') : t(key.content_retention_days === 1 ? 'retainedDay' : 'retainedDays', { days: key.content_retention_days }) }}</td>
            <td>{{ formatDate(key.last_used_at) }}</td>
            <td class="align-right row-actions"><button class="text-button" type="button" :disabled="locked(key.id)" @click="openEdit(key)">{{ t('edit') }}</button><button class="text-button" type="button" :disabled="locked(key.id)" @click="rotate(key)">{{ t('rotate') }}</button><button class="text-button text-button--danger" type="button" :disabled="locked(key.id)" @click="remove(key)">{{ t('delete') }}</button></td>
          </tr>
          <tr v-if="!loading && !loadError && !keys.length"><td colspan="7" class="empty-cell">{{ t('empty') }}</td></tr>
        </tbody>
      </table></TableWrap>
    </section>

    <ModalDialog v-if="editing" wide :busy="editing.saving" :dirty="dirty" :error="editing.error" :title="editing.record ? t('editTitle', { name: editing.record.name }) : t('createTitle')" @close="close">
      <form id="key-form" class="form-stack editor-form" @submit.prevent="save">
        <fieldset class="form-stack">
          <legend>{{ t('basic') }}</legend>
          <div class="form-grid">
            <FormField :label="t('name')" v-slot="control">
              <input v-bind="control" v-model.trim="form.name" required :placeholder="t('nameHint')" />
            </FormField>
            <FormField toggle :label="t('enabled')" v-slot="control">
              <input v-bind="control" v-model="form.enabled" type="checkbox" />
            </FormField>
          </div>
        </fieldset>

        <fieldset class="form-stack">
          <legend>{{ t('permissions') }} <SettingHelp :label="t('permissions')" :text="t('permissionsHelp')" /></legend>
          <p v-if="modelsUnknown" class="inline-warning">
            {{ t(loading ? 'loadingModels' : 'unreadModels') }}
            <button v-if="!loading" class="text-button" type="button" @click="load()">{{ t('reload') }}</button>
          </p>
          <div class="segmented">
            <label><input v-model="form.permission_mode" type="radio" name="permission_mode" value="all" />{{ t('allModels') }}</label>
            <label><input v-model="form.permission_mode" type="radio" name="permission_mode" value="selected" />{{ t('selectedModels') }}</label>
          </div>
          <template v-if="form.permission_mode === 'selected'">
            <div class="selection-list selection-list--models">
              <label v-for="model in models" :key="`${model.kind}:${model.id}`">
                <input v-model="form.allowed_models" type="checkbox" :value="model.id" />
                <span><strong>{{ model.id }}</strong><small>{{ t(model.kind === 'group' ? 'group' : 'route') }}</small></span>
              </label>
              <label v-for="id in unlistedPermissions" :key="`unlisted:${id}`">
                <input v-model="form.allowed_models" type="checkbox" :value="id" />
                <span><strong>{{ id }}</strong><small>{{ !modelsUnknown ? t('hiddenPermission') : t('existingPermission') }}</small></span>
              </label>
              <p v-if="modelsRead && !models.length && !unlistedPermissions.length" class="empty-text">{{ t('noPublicModels') }}</p>
            </div>
            <p v-if="!form.allowed_models.length" class="inline-warning">{{ t('noSelection') }}</p>
          </template>
          <p v-else-if="editing.record?.permission_mode === 'selected'" class="inline-warning">{{ t('expandedAccess') }}</p>
        </fieldset>

        <fieldset class="form-stack">
          <legend>
            {{ t('requestLimits') }}
            <SettingHelp :label="t('requestLimits')" :text="t('limitsHelp', { time: scheduleTime(0), zone: selectedZoneName })" description-id="key-limits-help" />
          </legend>
          <div class="form-grid">
            <FormField :label="t('rpm')" v-slot="control">
              <input v-bind="control" v-model="form.rpm_limit" aria-describedby="key-limits-help" type="number" min="1" :placeholder="t('blankUnlimited')" />
            </FormField>
            <FormField :label="t('dailyQuota')" v-slot="control">
              <input v-bind="control" v-model="form.daily_limit" aria-describedby="key-limits-help" type="number" min="1" :placeholder="t('blankUnlimited')" />
            </FormField>
          </div>
        </fieldset>

        <fieldset class="form-stack">
          <legend>{{ t('content') }}</legend>
          <FormField toggle :label="t('saveContent')" :help="form.save_content ? t('retentionHelp') : t('saveContentHint')" v-slot="control">
            <input v-bind="control" v-model="form.save_content" type="checkbox" />
          </FormField>
          <template v-if="form.save_content">
            <p class="inline-warning">{{ t('contentRisk') }}</p>
            <div class="form-grid">
              <FormField :label="t('retention')" v-slot="control">
                <select v-bind="control" v-model="form.retention_mode">
                  <option value="1">{{ t('day') }}</option>
                  <option v-for="days in ['3', '7', '30', '90']" :key="days" :value="days">{{ t('days', { days }) }}</option>
                  <option value="custom">{{ t('custom') }}</option>
                  <option value="forever">{{ t('forever') }}</option>
                </select>
              </FormField>
              <FormField v-if="form.retention_mode === 'custom'" :label="t('customDays')" v-slot="control">
                <input v-bind="control" v-model="form.custom_retention_days" type="number" min="1" required />
              </FormField>
            </div>
          </template>
        </fieldset>

        <fieldset class="form-stack key-reasoning-policy">
          <legend>{{ t('reasoning') }} <SettingHelp :label="t('reasoning')" :text="t('reasoningIntro')" /></legend>
          <div v-if="form.reasoning_policy.default.mode === 'force'" class="key-reasoning-compatibility">
            <p><strong>{{ t('forcedDefault', { effort: form.reasoning_policy.default.effort ?? t('unset') }) }}</strong> {{ t('keepDefault') }}</p>
            <button class="button button--small button--secondary" type="button" @click="restoreDefaultFollow">{{ t('restoreDefault') }}</button>
          </div>
          <div class="key-reasoning-actions">
            <span v-if="form.reasoning_policy.default.mode === 'follow'">{{ t('defaultFollow') }}</span>
            <button class="button button--secondary" type="button" :disabled="!unconfiguredModels.length" @click="openAddModels">{{ t('addSettings') }}</button>
          </div>
          <div v-if="addingModels" class="key-reasoning-picker">
            <label>{{ t('searchAvailable') }}<input v-model="candidateSearch" type="search" :placeholder="t('searchPermitted')" @keydown.enter.prevent /></label>
            <div class="selection-list selection-list--models key-reasoning-candidates">
              <label v-for="model in candidateModels" :key="model.id"><input v-model="selectedReasoningModels" type="checkbox" :value="model.id" /><span><strong class="mono">{{ model.id }}</strong><small>{{ t(model.kind === 'group' ? 'group' : 'route') }}</small></span></label>
              <p v-if="!candidateModels.length" class="empty-text">{{ unconfiguredModels.length ? t('noMatch') : t('noCandidates') }}</p>
            </div>
            <div class="key-reasoning-picker-actions"><button class="button button--small button--quiet" type="button" @click="addingModels = false">{{ t('cancel') }}</button><button class="button button--small button--primary" type="button" :disabled="!selectedCandidates.length" @click="addModelSettings">{{ t('addSelected', { count: selectedCandidates.length }) }}</button></div>
          </div>
          <div v-if="policyModels.length" class="key-reasoning-configured">
            <h3>{{ t('configured', { count: policyModels.length }) }}</h3>
            <label>{{ t('searchConfigured') }}<input v-model="configuredSearch" type="search" :placeholder="t('searchName')" @keydown.enter.prevent /></label>
            <div class="key-reasoning-model-list">
              <div v-for="model in configuredModels" :key="model.id" class="key-reasoning-model" :class="{ 'key-reasoning-model--inactive': !model.applicable }">
                <div class="key-reasoning-model-name"><strong class="mono">{{ model.id }}</strong><small :class="{ 'key-reasoning-inactive': !model.applicable }">{{ modelsUnknown ? t('catalogPending') : model.unavailableReason || t(model.kind === 'group' ? 'group' : 'route') }}</small></div>
                <label>{{ t('effort') }}<select :value="model.rule.mode === 'follow' ? 'follow' : model.rule.effort" :disabled="!model.applicable" required @change="setModelEffort(model.id, ($event.target as HTMLSelectElement).value)"><option v-if="model.rule.mode === 'force' && !forceableEfforts(models, model.id).includes(model.rule.effort!)" :value="model.rule.effort" disabled>{{ !modelsUnknown ? t('unavailableEffort', { effort: model.rule.effort }) : model.rule.effort }}</option><option value="follow">{{ t('follow') }}</option><option v-for="effort in forceableEfforts(models, model.id)" :key="effort" :value="effort">{{ effort === 'none' ? t('none') : effort }}</option></select></label>
                <button class="text-button" type="button" @click="removeModelSetting(model.id)">{{ !model.applicable ? t('removeSetting') : form.reasoning_policy.default.mode === 'force' ? t('removeAndInherit') : model.rule.mode === 'follow' ? t('removeSetting') : t('restoreFollow') }}</button>
              </div>
              <p v-if="!configuredModels.length" class="empty-text">{{ t('noConfiguredMatch') }}</p>
            </div>
            <p v-if="!modelsUnknown && policyModels.some(model => !model.applicable)" class="diagnostic-note">{{ t('inactiveHint') }}</p>
          </div>
        </fieldset>
      </form>
      <template #footer><button class="button button--quiet" type="button" @click="close">{{ t('cancel') }}</button><button class="button button--primary" form="key-form" :disabled="editing.saving">{{ editing.saving ? t('saving') : editing.record ? t('save') : t('generate') }}</button></template>
    </ModalDialog>
  </div>
</template>

<style scoped>
.segmented { justify-self: start; }
.segmented label { white-space: normal; text-align: center; }
.segmented label:has(input:focus-visible) { box-shadow: inset 0 0 0 2px var(--accent); }
.selection-list--models, .key-reasoning-configured { margin-top: 0; }
.selection-list strong, .key-reasoning-model-name { overflow-wrap: anywhere; }
.key-reasoning-picker-actions { justify-content: flex-end; }
.key-reasoning-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  font-size: 0.83rem;
}
</style>
