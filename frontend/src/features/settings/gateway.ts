import { settingsText as t } from '../../i18n/messages/settings.ts'
import { computed, ref, shallowRef, triggerRef, watch } from 'vue'
import { api, ApiError, jsonBody } from '../../api.ts'
import { latest } from '../../editor.ts'
import { localizedError } from '../../i18n/core.ts'
import { noticeText, type Notice } from '../../i18n/notice.ts'
import { errorNotice } from '../../format.ts'
import type { SettingsFeedback } from './feedback.ts'
import { readMemorySnapshot, validMemoryDraft, validMemoryLimit, type MemorySnapshot } from './memory.ts'

interface SettingsDocument {
  revision: string
  memory_limit_mib?: number
  memory?: unknown
  timeouts: Record<'request_body' | 'connect' | 'failover_after' | 'max_duration' | 'stream_idle', number>
  retention: { metadata_days: number }
  allow_private_upstreams: boolean
}

export interface GatewaySettings {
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
function readSettings(answer: unknown, expectMemory = false) {
  const { revision, timeouts, retention, allow_private_upstreams, memory_limit_mib, memory } = (answer ?? {}) as Partial<SettingsDocument>
  const numbers = [
    timeouts?.request_body, timeouts?.connect, timeouts?.failover_after, timeouts?.max_duration,
    timeouts?.stream_idle, retention?.metadata_days,
  ]
  if (typeof revision !== 'string' || !revision.trim() || !timeouts || !retention
    || ((expectMemory || memory_limit_mib !== undefined) && !validMemoryLimit(memory_limit_mib))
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
    },
  }
  return { stored, snapshot: snapshot?.memory_limit_mib === memory_limit_mib ? snapshot : null }
}

// What each section saves. The other section's fields are left out and stay as they are stored.
const patches = (values: GatewaySettings, includeMemory = values.memory_limit_mib !== undefined) => ({
  gateway: {
    timeouts: {
      request_body: values.request_body_timeout_sec, connect: values.connect_timeout_sec, failover_after: values.failover_after_sec,
      max_duration: values.max_duration_sec || 0, stream_idle: values.stream_idle_timeout_sec,
    },
    allow_private_upstreams: values.allow_private_upstreams,
    ...(includeMemory ? { memory_limit_mib: values.memory_limit_mib === '' ? 0 : values.memory_limit_mib } : {}),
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
      settings.value = { ...answer.stored.values }
      stored.value = answer.stored
    } catch (reason) {
      if (current()) readFailure.value = errorNotice(reason)
    }
  }

  async function saveSettings(section: 'gateway' | 'retention') {
    if (!stored.value || !settings.value || saving.value) return
    const expectMemory = stored.value.values.memory_limit_mib !== undefined
    const limit = settings.value.memory_limit_mib
    if (section === 'gateway' && expectMemory && !validMemoryDraft(limit)) {
      clearSuccess()
      errors.gateway = () => t('invalidMemoryLimit')
      return
    }
    saving.value = true
    errors[section] = ''
    const current = clearSuccess()
    saveNotice = current
    try {
      const submitted = patches(settings.value, expectMemory)[section]
      const patch = { revision: stored.value.revision, ...submitted }
      const answer = readSettings(await api<unknown>('/settings', { method: 'PATCH', body: jsonBody(patch) }), expectMemory)
      // A rolling upgrade may first expose the field on a save. Initialize
      // only this newly available input and keep any newer edits untouched.
      const added = answer.stored.values.memory_limit_mib
      if (!expectMemory && added !== undefined && settings.value.memory_limit_mib === undefined) {
        saveNotice = undefined
        settings.value.memory_limit_mib = added
      }
      stored.value = answer.stored
      // Even two missing snapshots mark different revisions. Retire any pre-save read.
      if (answer.snapshot === null && initialMemory.value === null) triggerRef(initialMemory)
      else initialMemory.value = answer.snapshot
      outdated.value = false
      if (current() && jsonBody(submitted) === jsonBody(patches(stored.value.values, expectMemory)[section])) {
        saveNotice = showSuccess(() => section === 'gateway' ? t('savedGateway') : t('savedRetention'))
      }
    } catch (reason) {
      const refused = reason instanceof ApiError && reason.status >= 400
      const conflict = refused && reason.code === 'config_conflict'
      outdated.value ||= conflict || !refused
      const detail = errorNotice(reason)
      errors[section] = conflict ? () => t('conflict')
        : refused ? detail : () => t('uncertain', { error: noticeText(detail) })
    } finally { saving.value = false }
  }

  function afterImport(outcome: 'confirmed' | 'unknown', settingsChanged = false) {
    if (outcome === 'unknown') outdated.value = true
    // Unsaved changes stay on the old revision so a subsequent save can report a conflict.
    else if (!unsaved.value) void loadSettings()
    else if (settingsChanged) outdated.value = true
  }

  return { settings, initialMemory, readError, outdated, retentionChanged, loadSettings, saveSettings, afterImport }
}
