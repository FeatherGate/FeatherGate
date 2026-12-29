import { settingsText as t } from '../../i18n/messages/settings.ts'
import { ref } from 'vue'
import { api, jsonBody } from '../../api.ts'
import { latest } from '../../editor.ts'
import { errorNotice } from '../../format.ts'
import { changingAll } from '../../providerWork.ts'
import type { SettingsSection, SystemStatus } from '../../types'
import type { SettingsFeedback } from './feedback.ts'

interface StatusResponse extends SystemStatus {
  memory_alloc_bytes?: number
  last_automatic_sync_at?: number | string
  next_automatic_sync_at?: number | string
}

export type Maintenance = 'sync-all' | 'cleanup'

export function useSystemStatus({ errors, clearSuccess, showSuccess }: SettingsFeedback, currentSection: () => SettingsSection) {
  const status = ref<SystemStatus | null>(null)
  const statusLoading = ref(false)
  const statusStale = ref(false)
  const maintenance = ref<Maintenance | ''>('')
  const startStatus = latest()

  async function loadStatus() {
    const current = startStatus()
    statusLoading.value = true
    errors.status = ''
    try {
      const statusData = await api<StatusResponse>('/system/status')
      if (!current()) return
      statusStale.value = false
      status.value = {
        ...statusData,
        memory_bytes: statusData.memory_bytes ?? statusData.memory_alloc_bytes ?? 0,
        last_provider_sync_at: statusData.last_provider_sync_at ?? statusData.last_automatic_sync_at,
        next_provider_sync_at: statusData.next_provider_sync_at ?? statusData.next_automatic_sync_at,
      }
    } catch (reason) {
      if (current()) {
        statusStale.value = true
        errors.status = errorNotice(reason)
      }
    } finally {
      if (current()) statusLoading.value = false
    }
  }

  async function runMaintenance(action: Maintenance) {
    const section = currentSection()
    maintenance.value = action
    clearSuccess()
    errors[section] = ''
    try {
      const post = (path: string) => api(path, { method: 'POST', body: jsonBody({}) })
      if (action === 'cleanup') await post('/system/cleanup')
      else if (!await changingAll('sync', () => post('/providers/sync-all'))) return
      showSuccess(() => action === 'sync-all' ? t('syncDone') : t('cleanDone'))
      await loadStatus()
    } catch (reason) { errors[section] = errorNotice(reason) }
    finally { maintenance.value = '' }
  }

  return { status, statusLoading, statusStale, maintenance, loadStatus, runMaintenance }
}
