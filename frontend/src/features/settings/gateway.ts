import { settingsText as t } from '../../i18n/messages/settings.ts'
import { computed, ref, shallowRef, triggerRef, watch } from 'vue'
import { api, ApiError, jsonBody } from '../../api.ts'
import { latest } from '../../editor.ts'
import { localizedError } from '../../i18n/core.ts'
import { noticeText, type Notice } from '../../i18n/notice.ts'
import { errorNotice } from '../../format.ts'
import type { SettingsFeedback } from './feedback.ts'
import { readMemorySnapshot, validMemoryDraft, validMemoryLimit, type MemorySnapshot } from './memory.ts'

interface ProbePolicy {
  catalog_enabled: boolean
  text_enabled: boolean
  daily_limit: number
  incident_limit: number
}

function validPolicy(input: unknown): input is ProbePolicy {
  const p = input as Partial<ProbePolicy> | null
  const limit = (n: unknown, max: number) => typeof n === 'number' && Number.isInteger(n) && n >= 1 && n <= max
  return typeof p?.catalog_enabled === 'boolean' && typeof p.text_enabled === 'boolean' && Object.keys(p).length === 4
    && limit(p.daily_limit, 1000) && limit(p.incident_limit, 32)
}

interface SettingsDocument {
  health_probes?: ProbePolicy
  revision: string
  memory_limit_mib?: number
  memory?: unknown
  timeouts: Record<'request_body' | 'connect' | 'failover_after' | 'max_duration' | 'stream_idle', number>
  retention: { metadata_days: number }
  allow_private_upstreams: boolean
}

export interface GatewaySettings {
  health_probes?: ProbePolicy
  // Undefined means an older gateway. A blank input restores automatic sizing.
  memory_limit_mib?: number | string
  request_body_timeout_sec: number
  connect_timeout_sec: number
  failover_after_sec: number
  // Empty means no limit, which the API stores as 0.
  max_duration_sec: number | ''
  stream_idle_timeout_sec: number
  metadata_retention_days: number
  allow_private_upstreams: boolean
}

interface StoredSettings {
  revision: string
  values: GatewaySettings
}

// Values missing from an answer are an error: a default in their place could be saved unnoticed.
function readSettings(answer: unknown, expected?: GatewaySettings) {
  const { revision, timeouts, retention, allow_private_upstreams, memory_limit_mib, memory, health_probes } = (answer ?? {}) as Partial<SettingsDocument>
  const numbers = [
    timeouts?.request_body, timeouts?.connect, timeouts?.failover_after, timeouts?.max_duration,
    timeouts?.stream_idle, retention?.metadata_days,
  ]
  if (typeof revision !== 'string' || !revision.trim() || !timeouts || !retention
    || ((expected?.memory_limit_mib !== undefined || memory_limit_mib !== undefined) && !validMemoryLimit(memory_limit_mib))
    || ((expected?.health_probes !== undefined || health_probes !== undefined) && !validPolicy(health_probes))
    || typeof allow_private_upstreams !== 'boolean' || !numbers.every(Number.isFinite)) {
    throw localizedError(() => t('partialSettings'))
  }
  const snapshot = readMemorySnapshot(memory)
  const stored: StoredSettings = {
    revision,
    values: {
      request_body_timeout_sec: timeouts.request_body,
      connect_timeout_sec: timeouts.connect,
      failover_after_sec: timeouts.failover_after,
      max_duration_sec: timeouts.max_duration || '',
      stream_idle_timeout_sec: timeouts.stream_idle,
      metadata_retention_days: retention.metadata_days,
      allow_private_upstreams,
      memory_limit_mib: memory_limit_mib === 0 ? '' : memory_limit_mib,
      health_probes: health_probes && {
        catalog_enabled: health_probes.catalog_enabled, text_enabled: health_probes.text_enabled,
        daily_limit: health_probes.daily_limit, incident_limit: health_probes.incident_limit,
      },
    },
  }
  return { stored, snapshot: snapshot?.memory_limit_mib === memory_limit_mib ? snapshot : null }
}

// What each section saves. The other section's fields are left out and stay as they are stored.
const patches = (values: GatewaySettings, supported = values) => ({
  gateway: {
    timeouts: {
      request_body: values.request_body_timeout_sec, connect: values.connect_timeout_sec, failover_after: values.failover_after_sec,
      max_duration: values.max_duration_sec || 0, stream_idle: values.stream_idle_timeout_sec,
    },
    allow_private_upstreams: values.allow_private_upstreams,
    ...(supported.memory_limit_mib !== undefined ? { memory_limit_mib: values.memory_limit_mib === '' ? 0 : values.memory_limit_mib } : {}),
    ...(supported.health_probes ? { health_probes: { ...values.health_probes } } : {}),
  },
  retention: { retention: { metadata_days: values.metadata_retention_days } },
})

export function useGatewaySettings({ saving, errors, clearSuccess, showSuccess }: SettingsFeedback) {
  // Both sections use one revision. A save updates the baseline without overwriting either draft.
  const stored = shallowRef<StoredSettings | null>(null)
  const settings = ref<GatewaySettings | null>(null)
  const initialMemory = shallowRef<MemorySnapshot | null>(null)
  const readFailure = shallowRef<Notice | null>(null)
  const readError = computed(() => readFailure.value === null ? null : noticeText(readFailure.value))
  const outdated = ref(false)
  const savingProbes = ref(false)
  const probeNotice = computed(() => {
    const saved = stored.value?.values.health_probes
    const draft = settings.value?.health_probes
    if (!saved || !draft) return ''
    if (outdated.value) return t('probeUncertain')
    if (savingProbes.value) return t('probeSaving')
    if (draft.text_enabled === saved.text_enabled) return ''
    return t(saved.text_enabled ? 'probeStillOn' : 'probeStillOff')
  })
  const unsaved = computed(() => stored.value !== null && settings.value !== null &&
    jsonBody(patches(settings.value)) !== jsonBody(patches(stored.value.values)))
  const retentionChanged = computed(() => settings.value?.metadata_retention_days !== stored.value?.values.metadata_retention_days)

  // An edit cancels only this save's banner, never the result of a cleanup or import.
  let saveNotice: (() => boolean) | undefined
  watch(settings, () => { if (saveNotice?.()) clearSuccess() }, { deep: true, flush: 'sync' })

  const startSettings = latest()

  // Discards unsaved changes: the forms are gone until the answer arrives.
  async function loadSettings() {
    const current = startSettings()
    stored.value = null
    settings.value = null
    initialMemory.value = null
    readFailure.value = null
    errors.gateway = errors.retention = ''
    outdated.value = false
    try {
      const answer = readSettings(await api<unknown>('/settings'))
      if (!current()) return
      initialMemory.value = answer.snapshot
      // Neither the stored baseline nor an in-flight PATCH shares the editable policy.
      const values = answer.stored.values
      settings.value = { ...values, health_probes: values.health_probes && { ...values.health_probes } }
      stored.value = answer.stored
    } catch (reason) {
      if (current()) readFailure.value = errorNotice(reason)
    }
  }

  async function saveSettings(section: 'gateway' | 'retention') {
    if (!stored.value || !settings.value || saving.value) return
    const supported = stored.value.values
    if (section === 'gateway' && supported.health_probes && !validPolicy(settings.value.health_probes)) {
      clearSuccess()
      errors.gateway = () => t('invalidProbePolicy')
      return
    }
    if (section === 'gateway' && supported.memory_limit_mib !== undefined && !validMemoryDraft(settings.value.memory_limit_mib)) {
      clearSuccess()
      errors.gateway = () => t('invalidMemoryLimit')
      return
    }
    saving.value = true
    savingProbes.value = section === 'gateway' && !!supported.health_probes
    errors[section] = ''
    const current = clearSuccess()
    saveNotice = current
    try {
      const submitted = patches(settings.value, supported)[section]
      const patch = { revision: stored.value.revision, ...submitted }
      const answer = readSettings(await api<unknown>('/settings', { method: 'PATCH', body: jsonBody(patch) }), supported)
      // A rolling upgrade can add settings on a save. Only fill newly available inputs.
      const added = answer.stored.values
      if (supported.memory_limit_mib === undefined && added.memory_limit_mib !== undefined && settings.value.memory_limit_mib === undefined) {
        saveNotice = undefined
        settings.value.memory_limit_mib = added.memory_limit_mib
      }
      if (!supported.health_probes && added.health_probes && !settings.value.health_probes) {
        saveNotice = undefined
        settings.value.health_probes = { ...added.health_probes }
      }
      stored.value = answer.stored
      // Even two missing snapshots mark different revisions. Retire any pre-save read.
      if (answer.snapshot === null && initialMemory.value === null) triggerRef(initialMemory)
      else initialMemory.value = answer.snapshot
      outdated.value = false
      if (current() && jsonBody(submitted) === jsonBody(patches(stored.value.values, supported)[section])) {
        saveNotice = showSuccess(() => section === 'gateway' ? t('savedGateway') : t('savedRetention'))
      }
    } catch (reason) {
      // A server error can follow a committed change to the paid check policy.
      const refused = reason instanceof ApiError && reason.status >= 400 && (!savingProbes.value || reason.status < 500)
      const conflict = refused && (reason.code === 'config_conflict' || (savingProbes.value && reason.status === 409))
      outdated.value ||= conflict || !refused
      const detail = errorNotice(reason)
      errors[section] = conflict ? () => t('conflict')
        : refused ? detail : () => t('uncertain', { error: noticeText(detail) })
    } finally {
      savingProbes.value = false
      saving.value = false
    }
  }

  function afterImport(outcome: 'confirmed' | 'unknown', settingsChanged = false) {
    if (outcome === 'unknown') outdated.value = true
    // Unsaved changes stay on the old revision so a subsequent save can report a conflict.
    else if (!unsaved.value) void loadSettings()
    else if (settingsChanged) outdated.value = true
  }

  return { settings, initialMemory, readError, outdated, probeNotice, retentionChanged, loadSettings, saveSettings, afterImport }
}
