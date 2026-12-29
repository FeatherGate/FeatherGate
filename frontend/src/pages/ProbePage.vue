<script setup lang="ts">
import { probeText as t } from '../i18n/messages/probe.ts'
import { probeAccountNotesText } from '../i18n/messages/probeAccountNotes.ts'
import { computed, onBeforeUnmount, reactive, ref, shallowRef, watch } from 'vue'
import { language } from '../i18n/core.ts'
import { api, jsonBody } from '../api.ts'
import { useKeyDestination } from '../useKeyDestination.ts'
import NavIcon from '../components/NavIcon.vue'
import FormField from '../components/FormField.vue'
import SettingHelp from '../components/SettingHelp.vue'
import ModalDialog from '../components/ModalDialog.vue'
import PageErrors from '../components/PageErrors.vue'
import PageHeader from '../components/PageHeader.vue'
import StatusPill from '../components/StatusPill.vue'
import type { Protocol, Provider } from '../types.ts'
import { useDirty } from '../dirty.ts'
import { refreshShown, useRecords } from '../editor.ts'
import { errorMessage } from '../format.ts'
import { useReveal } from '../reveal.ts'
import { findUpstreamPreset, upstreamPresets, type UpstreamPresetID } from '../upstreamPresets.ts'

interface ProbeResult {
  success: boolean
  detected_protocol?: Protocol
  http_status?: number
  models?: string[]
  model_details?: ProbeModelDetail[]
  requested_model?: string
  requested_model_found?: boolean
  account?: ProbeAccount
  error?: string
  debug?: unknown
}

interface ProbeModelDetail {
  id: string
  metadata?: { gateway_documented_profile?: { stale?: boolean }; gateway_documentation_status?: unknown }
  capabilities?: Record<string, string>
}

interface ProbeAccount {
  supported: boolean
  success: boolean
  endpoint?: string
  http_status?: number
  data?: unknown
  error?: string
  note?: string
  note_code?: string
  debug?: ProbeDebug
}

interface ProbeDebug {
  url?: string
  method?: string
  headers?: Record<string, string>
  response_headers?: Record<string, string>
  response_shape?: string
  raw_response?: string
}

interface ProbeEnvelope {
  attempts: Array<{
    protocol: Protocol
    success: boolean
    http_status?: number
    models?: Array<string | { id?: string }>
    model_details?: ProbeModelDetail[]
    requested_model?: string
    requested_model_found?: boolean
    account?: ProbeAccount
    error?: string
    duration_ms?: number
    debug?: ProbeDebug
  }>
  credentials_persisted: boolean
}

interface BalanceMetric {
  id: string
  label: string
  value: string
  currency?: string
}

const balanceFieldDefinitions = [
  ['total_balance', 'total'],
  ['totalBalance', 'total'],
  ['available_balance', 'available'],
  ['availableBalance', 'available'],
  ['balance', 'balance'],
  ['cash_balance', 'cash'],
  ['total_cash_balance', 'cash'],
  ['topped_up_balance', 'prepaid'],
  ['charge_balance', 'prepaid'],
  ['chargeBalance', 'prepaid'],
  ['voucher_balance', 'credit'],
  ['total_voucher_balance', 'credit'],
  ['granted_balance', 'credit'],
] as const

const form = reactive({ base_url: '', api_key: '', model: '', protocol: 'auto' as Protocol | 'auto' })
const keyWarning = useKeyDestination(form)
const urlPreset = ref<UpstreamPresetID>('custom')
const result = ref<ProbeResult | null>(null)
const loading = ref(false)
const error = shallowRef<() => string>()
const notice = shallowRef<() => string>()
const { editing, failures, open, close, submit } = useRecords<Provider>('probe')
const providerName = ref('')
const providerNote = ref('')
const { dirty, markClean } = useDirty(() => [providerName.value, providerNote.value])
const balanceMetrics = computed(() => extractBalanceMetrics(result.value?.account?.data))
const canSaveProvider = computed(() => Boolean(
  result.value?.detected_protocol
  || (form.protocol !== 'auto' && form.model.trim()),
))
const panel = ref<HTMLElement | null>(null)
const reveal = useReveal(panel)
watch(result, (value) => reveal(value !== null), { flush: 'post' })
let probeInputRevision = 0
let probeController: AbortController | null = null
let activeProbeID = 0

watch(
  () => [form.base_url, form.api_key, form.model, form.protocol, urlPreset.value],
  () => {
    probeInputRevision += 1
    result.value = null
    error.value = undefined
    close()
  },
  { flush: 'sync' },
)

function clearTemporarySecret() {
  form.api_key = ''
}

function applyURLPreset() {
  const preset = findUpstreamPreset(urlPreset.value)
  if (!preset) return
  form.base_url = preset.url
  form.protocol = preset.protocol
}

async function probe() {
  if (probeController) return
  const inputRevision = probeInputRevision
  const probeID = ++activeProbeID
  const controller = new AbortController()
  probeController = controller
  loading.value = true
  error.value = undefined
  notice.value = undefined
  result.value = null
  try {
    const payload = await api<ProbeEnvelope>('/tools/probe', {
      method: 'POST',
      body: jsonBody({
        base_url: form.base_url,
        api_key: form.api_key,
        model: form.model,
        protocol: form.protocol,
        preset_id: urlPreset.value === 'custom' ? '' : urlPreset.value,
      }),
      signal: controller.signal,
    })
    if (probeID !== activeProbeID) return
    if (inputRevision !== probeInputRevision) {
      error.value = () => t('changed')
      return
    }
    const attempts = Array.isArray(payload.attempts)
      ? payload.attempts.filter((item) => item !== null && typeof item === 'object')
      : []
    const attempt = attempts.find((item) => item.success) ?? attempts.at(-1)
    result.value = {
      success: Boolean(attempt?.success),
      detected_protocol: attempt?.success ? attempt.protocol : undefined,
      http_status: attempt?.http_status,
      models: (Array.isArray(attempt?.models) ? attempt.models : []).map((model) => typeof model === 'string' ? model : (model?.id ?? '')).filter(Boolean),
      model_details: Array.isArray(attempt?.model_details) ? attempt.model_details : [],
      requested_model: attempt?.requested_model,
      requested_model_found: attempt?.requested_model_found,
      account: attempt?.account,
      error: attempt?.error,
      debug: {
        attempts: attempts.map((item) => ({
          protocol: item.protocol,
          success: item.success,
          http_status: item.http_status,
          duration_ms: item.duration_ms,
          error: item.error,
          requested_model: item.requested_model,
          requested_model_found: item.requested_model_found,
          account: item.account?.note ? { note_code: item.account.note_code, note: item.account.note } : undefined,
          debug: item.debug,
        })),
        credentials_persisted: Boolean(payload.credentials_persisted),
      },
    }
  } catch (reason) {
    if (probeID !== activeProbeID) return
    if (inputRevision === probeInputRevision) {
      error.value = controller.signal.aborted ? () => t('stopped') : () => errorMessage(reason)
    }
  } finally {
    if (probeController === controller) {
      probeController = null
      loading.value = false
    }
  }
}

function stopProbe() {
  if (!probeController) return
  activeProbeID += 1
  probeController.abort()
  probeController = null
  loading.value = false
  result.value = null
  error.value = () => t('stopped')
}

// Translate only explicit gateway notes. An upstream note or an older
// response without a code always keeps its original text.
function accountNote(account: ProbeAccount) {
  const code = account.note_code
  if (account.supported === false && typeof code === 'string' && Object.hasOwn(probeAccountNotesText.catalog, code)) {
    return probeAccountNotesText(code as keyof typeof probeAccountNotesText.catalog)
  }
  return account.note
}

function metadataNote(metadata: ProbeModelDetail['metadata']): string {
  if (!metadata) return t('idOnly')
  if (metadata.gateway_documented_profile) return metadata.gateway_documented_profile.stale ? t('stale') : t('documented')
  return metadata.gateway_documentation_status ? t('unknownSpecs') : t('metadata')
}

function prettyJSON(value: unknown): string {
  if (typeof value === 'string') return value
  try {
    return JSON.stringify(value, null, 2) ?? String(value)
  } catch {
    return String(value)
  }
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return undefined
  return value as Record<string, unknown>
}

function balanceValue(value: unknown): string | undefined {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return new Intl.NumberFormat(language.value, { maximumFractionDigits: 8 }).format(value)
  }
  if (typeof value === 'string' && value.trim() !== '') return value.trim()
  return undefined
}

function extractBalanceMetrics(value: unknown): BalanceMetric[] {
  const root = asRecord(value)
  if (!root) return []
  const records: Array<{ record: Record<string, unknown>; source: string }> = [{ record: root, source: 'root' }]
  const nested = asRecord(root.data)
  if (nested) records.push({ record: nested, source: 'data' })

  for (const container of [root, nested]) {
    if (!container || !Array.isArray(container.balance_infos)) continue
    container.balance_infos.forEach((item, index) => {
      const record = asRecord(item)
      if (record) records.push({ record, source: `balance-${index}` })
    })
  }

  const metrics: BalanceMetric[] = []
  const seen = new Set<string>()
  for (const { record, source } of records) {
    const currency = typeof record.currency === 'string' ? record.currency.trim().toUpperCase() : undefined
    for (const [key, label] of balanceFieldDefinitions) {
      const formatted = balanceValue(record[key])
      if (formatted === undefined) continue
      const identity = `${currency ?? ''}:${label}:${formatted}`
      if (seen.has(identity)) continue
      seen.add(identity)
      metrics.push({ id: `${source}-${key}`, label: t(label), value: formatted, currency })
    }
  }
  return metrics
}

function openSave() {
  providerName.value = new URL(form.base_url).hostname
  providerNote.value = t('defaultNote')
  markClean()
  open(null)
}

async function saveProvider() {
  if (!result.value?.detected_protocol && form.protocol === 'auto') return
  const name = providerName.value
  const withModel = Boolean(form.model.trim())
  const saved = await submit(name, () => api<{ sync_error?: string }>('/providers', {
    method: 'POST',
    body: jsonBody({
      name,
      protocol: result.value?.detected_protocol ?? form.protocol,
      base_url: form.base_url,
      api_key: form.api_key,
      model: form.model.trim(),
      note: providerNote.value,
      auto_sync: true,
    }),
  }))
  if (!saved) return
  const syncError = saved.answer.sync_error
  notice.value = syncError
    ? () => t(withModel ? 'syncFailureWithModel' : 'syncFailure', { name, error: syncError })
    : () => t(withModel ? 'savedWithModel' : 'saved', { name })
  // Once the dialog was closed, the inputs belong to the next probe.
  if (saved.wasOpen) clearTemporarySecret()
  // The page may have been left for one that lists the providers.
  await refreshShown('providers')
}

onBeforeUnmount(() => {
  probeController?.abort()
  clearTemporarySecret()
})
</script>

<template>
  <div>
    <PageHeader eyebrow="API Toolbox" :title="t('title')" :description="t('description')" />

    <div class="tool-grid">
      <section class="panel tool-form-panel">
        <form class="form-stack editor-form" autocomplete="off" @submit.prevent="probe">
          <fieldset class="form-stack">
            <legend>{{ t('connection') }}</legend>
            <div class="form-grid">
              <FormField :label="t('preset')" :help="t('presetHelp')" v-slot="control">
                <select v-bind="control" v-model="urlPreset" @change="applyURLPreset">
                  <option value="custom">{{ t('custom') }}</option>
                  <option v-for="preset in upstreamPresets" :key="preset.id" :value="preset.id">{{ preset.label }}</option>
                </select>
              </FormField>
              <FormField :label="t('protocol')" :help="t('protocolHelp')" v-slot="control">
                <select v-bind="control" v-model="form.protocol">
                  <option value="auto">{{ t('auto') }}</option>
                  <option value="openai">OpenAI-compatible</option>
                  <option value="anthropic">Anthropic</option>
                  <option value="gemini">Gemini</option>
                </select>
              </FormField>
            </div>
            <FormField label="Base URL" :help="t('urlHelp')" v-slot="control">
              <input v-bind="control" v-model.trim="form.base_url" required type="url" name="probe_upstream_base_url" autocomplete="off" spellcheck="false" placeholder="https://api.example.com/v1" @input="urlPreset = 'custom'" />
            </FormField>
            <FormField label="API Key" :help="t('keyHelp')" v-slot="control">
              <input v-bind="control" v-model="form.api_key" required type="password" name="probe_temporary_api_key" autocomplete="new-password" spellcheck="false" data-form-type="other" :placeholder="t('keyPlaceholder')" />
            </FormField>
            <p v-if="keyWarning" class="inline-warning" role="status">{{ keyWarning }}</p>
            <p class="privacy-note">{{ t('credentialsNote') }}</p>
          </fieldset>
          <fieldset class="form-stack">
            <legend>{{ t('catalog') }}</legend>
            <FormField :label="t('model')" :help="t('modelHint')" v-slot="control">
              <input v-bind="control" v-model.trim="form.model" name="probe_model_name" autocomplete="off" spellcheck="false" :placeholder="t('modelPlaceholder')" />
            </FormField>
          </fieldset>
          <div class="probe-actions">
            <button class="button button--primary button--block" type="submit" :disabled="loading">{{ loading ? t('loading') : t('start') }}</button>
            <button v-if="loading" class="button button--danger button--block" type="button" @click="stopProbe">{{ t('stop') }}</button>
          </div>
        </form>
        <PageErrors :failures="failures" load-error="" :error="error?.() ?? ''" @dismiss="failures.splice($event, 1)" />
        <p v-if="notice" class="inline-warning" role="status">{{ notice() }}</p>
      </section>

      <section ref="panel" class="panel probe-result">
        <div v-if="!result" class="empty-panel"><span class="empty-mark"><NavIcon name="probe" /></span><strong>{{ t('waiting') }}</strong><p>{{ t('waitingHint') }}</p></div>
        <template v-else>
          <header class="panel-header"><div><p class="eyebrow">Probe result</p><h2>{{ result.success ? t('success') : t('failure') }}</h2></div><StatusPill :value="result.success ? 'success' : 'failed'" /></header>
          <dl class="detail-grid"><div><dt>{{ t('protocol') }}</dt><dd>{{ result.detected_protocol ?? t('unknownProtocol') }}</dd></div><div><dt>{{ t('httpStatus') }}</dt><dd>{{ result.http_status ?? '—' }}</dd></div><div><dt>{{ t('models') }}</dt><dd>{{ result.models?.length ?? 0 }}</dd></div></dl>
          <p v-if="result.error" class="inline-warning" role="alert">{{ result.error }}</p>
          <p v-if="result.requested_model && result.requested_model_found" class="success-text">{{ t('found') }} <code>{{ result.requested_model }}</code>{{ t('period') }}</p>
          <p v-else-if="result.requested_model" class="inline-warning">{{ t(result.success ? 'missing' : 'unverified') }} <code>{{ result.requested_model }}</code>{{ t(canSaveProvider ? 'missingHint' : 'period') }}</p>
          <p v-if="!canSaveProvider" class="inline-warning">{{ t('manualSteps') }}</p>
          <div v-else class="probe-next">
            <p>{{ t('resultHint') }}</p>
            <button class="button button--primary" type="button" @click="openSave">{{ result.success ? t('saveAs') : t('saveManual') }}</button>
          </div>
          <div v-if="result.models?.length" class="model-chip-list"><code v-for="model in result.models" :key="model">{{ model }}</code></div>
          <section v-if="result.account" class="probe-account">
            <div class="probe-account-header">
              <div><p class="eyebrow">Account / Balance</p><strong>{{ result.account.supported ? (result.account.success ? t('account') : t('accountFailure')) : t('noEndpoint') }}</strong></div>
              <div v-if="result.account.supported" class="probe-account-status"><StatusPill :value="result.account.success ? 'success' : 'failed'" /><span>HTTP {{ result.account.http_status ?? '—' }}</span></div>
            </div>
            <p v-if="result.account.note" class="muted">{{ accountNote(result.account) }}</p>
            <p v-if="result.account.error" class="inline-warning">{{ result.account.error }}</p>
            <dl v-if="balanceMetrics.length" class="balance-metric-grid">
              <div v-for="metric in balanceMetrics" :key="metric.id">
                <dt>{{ metric.label }}</dt>
                <dd>{{ metric.value }}</dd>
                <small v-if="metric.currency">{{ metric.currency }}</small>
              </div>
            </dl>
            <p v-else-if="result.account.success && result.account.data !== undefined" class="muted">{{ t('noBalance') }}</p>
            <details v-if="result.account.data !== undefined" class="debug-block"><summary>{{ t('rawAccount') }}</summary><pre>{{ prettyJSON(result.account.data) }}</pre></details>
            <details v-if="result.account.debug" class="debug-block"><summary>{{ t('balanceDebug') }}</summary><pre>{{ prettyJSON(result.account.debug) }}</pre></details>
          </section>
          <div v-if="result.model_details?.length" class="probe-model-details">
            <div class="probe-model-title">
              <h3>{{ t('details') }}</h3>
              <SettingHelp :label="t('details')" :text="t('detailsHelp')" />
            </div>
            <details v-for="model in result.model_details" :key="model.id" class="debug-block">
              <summary><code>{{ model.id }}</code><span>{{ metadataNote(model.metadata) }}</span></summary>
              <pre>{{ prettyJSON(model.metadata ?? model) }}</pre>
            </details>
          </div>
          <details v-if="result.debug" class="debug-block"><summary>{{ t('debug') }}</summary><pre>{{ JSON.stringify(result.debug, null, 2) }}</pre></details>
        </template>
      </section>
    </div>

    <ModalDialog v-if="editing" :busy="editing.saving" :dirty="dirty" :error="editing.error" :title="t('saveAs')" @close="close">
      <form id="probe-save-form" class="form-stack editor-form" @submit.prevent="saveProvider">
        <p class="inline-warning">{{ t('saveRisk') }}</p>
        <fieldset class="form-stack">
          <legend>{{ t('providerDetails') }}</legend>
          <FormField :label="t('providerName')" :help="t('nameHelp')" v-slot="control">
            <input v-bind="control" v-model.trim="providerName" required />
          </FormField>
          <FormField :label="t('note')" :help="t('noteHelp')" v-slot="control">
            <textarea v-bind="control" v-model="providerNote" rows="2" />
          </FormField>
        </fieldset>
        <fieldset class="form-stack">
          <legend>{{ t('saveSummary') }}</legend>
          <dl class="probe-summary">
            <div><dt>{{ t('protocol') }}</dt><dd>{{ result?.detected_protocol ?? form.protocol }}</dd></div>
            <div v-if="form.model"><dt>{{ t('manualModel') }}</dt><dd><code>{{ form.model }}</code></dd></div>
          </dl>
          <p v-if="!result?.success" class="inline-warning">{{ t('unverifiedConnection') }}</p>
          <p v-else-if="result?.requested_model && result.requested_model_found === false" class="inline-warning">{{ t('unlistedModel') }}</p>
          <p>{{ t('saveHint') }}</p>
        </fieldset>
      </form>
      <template #footer><button class="button button--quiet" type="button" @click="close">{{ t('cancel') }}</button><button class="button button--primary" form="probe-save-form" :disabled="editing.saving">{{ editing.saving ? t('saving') : t('save') }}</button></template>
    </ModalDialog>
  </div>
</template>

<style scoped>
.tool-form-panel .privacy-note, #probe-save-form p, .probe-next p { margin: 0; }
.probe-result, .probe-summary, .tool-form-panel { min-width: 0; overflow-wrap: anywhere; }
.probe-result .panel-header, .probe-account-header { flex-wrap: wrap; gap: 8px; }
.probe-next, .probe-model-title { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.probe-next { gap: 12px; margin-block: 16px; }
.probe-next p { flex: 1 1 220px; font-size: 13px; }
.probe-model-title h3 { margin: 0; font-size: 15px; }
.probe-model-details, .probe-account { grid-template-columns: minmax(0, 1fr); }
.probe-model-details .debug-block summary { flex-wrap: wrap; gap: 6px; }
.probe-model-details .debug-block summary span { font-size: 12px; }
.balance-metric-grid > div { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 0 6px; }
.balance-metric-grid dd { grid-column: 1 / -1; grid-row: 2; }
.balance-metric-grid small { position: static; grid-column: 2; grid-row: 1; max-width: 7ch; }
.probe-summary { display: grid; gap: 8px; margin: 0; }
.probe-summary > div { display: flex; align-items: baseline; flex-wrap: wrap; gap: 4px 16px; }
.probe-summary dt { color: var(--ink-soft); }
.probe-summary dd { margin: 0; font-weight: 600; }
@media (max-width: 620px) {
  .probe-next .button { width: 100%; }
}
</style>
