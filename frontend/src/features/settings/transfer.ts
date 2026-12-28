import { settingsText as t } from '../../i18n/messages/settings.ts'
import { reactive, ref, shallowRef } from 'vue'
import { api, ApiError, downloadExport, jsonBody } from '../../api.ts'
import { latest } from '../../editor.ts'
import { localizedError } from '../../i18n/core.ts'
import { noticeText, type Notice } from '../../i18n/notice.ts'
import { errorNotice } from '../../format.ts'
import { changingAll, running } from '../../providerWork.ts'
import type { ImportSettingChange } from '../../types'
import type { SettingsFeedback } from './feedback.ts'

interface ImportChange {
  id: string
  kind: string
  name: string
  summary: string
}

interface ImportPreview {
  name: string
  // The parsed file these differences were computed for.
  config: unknown
  revision: string
  additions: ImportChange[]
  modifications: ImportChange[]
  conflicts: ImportChange[]
  settings: ImportSettingChange[]
}

interface PreviewResponse {
  revision: string
  add: string[]
  modify: string[]
  conflicts: string[]
  settings_changes: ImportSettingChange[]
}

export function useConfigTransfer(
  { saving, errors, clearSuccess, showSuccess }: SettingsFeedback,
  afterImport: (outcome: 'confirmed' | 'unknown', settingsChanged?: boolean) => void,
) {
  const importFile = shallowRef<{ name: string; text: string } | null>(null)
  const preview = shallowRef<ImportPreview | null>(null)
  // Imports that failed when another file had already been chosen.
  const importFailures = ref<Notice[]>([])
  const previewing = ref(false)
  const decisions = reactive<Record<string, 'current' | 'incoming'>>({})

  async function exportConfig() {
    errors.config = ''
    try { await downloadExport(); showSuccess(() => t('exported')) }
    catch (reason) { errors.config = errorNotice(reason) }
  }

  // Choosing a file, and asking for its preview, drops the answers still under way for an earlier one.
  const startImport = latest()

  async function selectImport(event: Event) {
    const input = event.target as HTMLInputElement
    const file = input.files?.[0]
    if (!file) return
    const current = startImport()
    input.value = ''
    importFile.value = preview.value = null
    previewing.value = false
    errors.config = ''
    try {
      const text = await file.text()
      if (current()) importFile.value = { name: file.name, text }
    } catch (reason) {
      const name = file.name
      const detail = errorNotice(reason)
      if (current()) errors.config = () => t('fileError', { file: name, error: noticeText(detail) })
    }
  }

  async function previewImport() {
    const file = importFile.value
    if (!file) return
    const current = startImport()
    preview.value = null
    previewing.value = true
    errors.config = ''
    try {
      const config: unknown = JSON.parse(file.text)
      const payload = await api<PreviewResponse>('/config/import/preview', { method: 'POST', body: file.text })
      if (!current()) return
      if (!payload?.revision?.trim() || ![payload.add, payload.modify, payload.conflicts, payload.settings_changes].every(Array.isArray)
        || payload.settings_changes.some(item => !item?.field || !(item.current === null || typeof item.current === 'boolean' || Number.isFinite(item.current))
          || !(typeof item.incoming === 'boolean' || Number.isFinite(item.incoming)))) {
        throw localizedError(() => t('partialPreview'))
      }
      const change = (id: string): ImportChange => {
        const [kind, ...name] = id.split(':')
        return { id, kind, name: name.join(':'), summary: id }
      }
      Object.keys(decisions).forEach((key) => delete decisions[key])
      for (const id of payload.conflicts) decisions[id] = 'current'
      preview.value = {
        name: file.name,
        config,
        revision: payload.revision,
        additions: payload.add.map(change),
        modifications: payload.modify.map(change),
        conflicts: payload.conflicts.map(change),
        settings: payload.settings_changes,
      }
    } catch (reason) { if (current()) errors.config = errorNotice(reason) }
    finally { if (current()) previewing.value = false }
  }

  async function applyImport() {
    const reviewed = preview.value
    if (!reviewed || saving.value || running.size) return
    const name = reviewed.name
    saving.value = true
    errors.config = ''
    clearSuccess()
    try {
      const backendDecisions = Object.fromEntries(Object.entries(decisions).map(([key, value]) => [key, value === 'incoming' ? 'import' : 'current']))
      const result = await changingAll('import', () => api<{ ok: boolean }>('/config/import/apply', {
        method: 'POST',
        body: jsonBody({ revision: reviewed.revision, config: reviewed.config, decisions: backendDecisions }),
      }))
      if (!result) return
      if (result.answer?.ok !== true) throw localizedError(() => t('noAck'))
      if (preview.value === reviewed) importFile.value = preview.value = null
      showSuccess(() => t('applied', { file: name }))
      afterImport('confirmed', reviewed.settings.length > 0)
    } catch (reason) {
      // A lost response can follow a successful commit. Do not invite a blind retry.
      const rejected = reason instanceof ApiError && reason.status >= 400 && reason.status < 500
      const changed = rejected && reason.status === 409
      const detail = errorNotice(reason)
      const message = () => rejected
        ? t('notImported', { file: name, message: changed ? t('importChanged') : noticeText(detail) })
        : t('unknownImport', { file: name })
      if (!rejected) afterImport('unknown')
      if (preview.value !== reviewed) importFailures.value.push(message)
      else {
        errors.config = message
        if (changed || !rejected) preview.value = null
      }
    } finally { saving.value = false }
  }

  return {
    importFailures,
    transfer: { importFile, preview, previewing, decisions, exportConfig, selectImport, previewImport, applyImport },
  }
}

export type ConfigTransfer = ReturnType<typeof useConfigTransfer>['transfer']
