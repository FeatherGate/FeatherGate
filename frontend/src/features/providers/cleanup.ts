import { providerText as t } from '../../i18n/messages/providers.ts'
import { computed, onBeforeUnmount, ref, type Ref } from 'vue'
import { api, jsonBody } from '../../api.ts'
import { refused } from '../../editor.ts'
import { noticeRef, noticeText, type Notice } from '../../i18n/notice.ts'
import { errorNotice } from '../../format.ts'
import { busy, modelsFor, running, withProviders, type Load } from '../../providerWork.ts'
import type { Provider } from '../../types.ts'
import type { useModelCatalog } from './catalog.ts'

interface CleanupPreview {
  provider_id: number
  min_missing_streak: number
  preview_token: string
  model_count: number
  route_count: number
  group_count: number
  membership_count: number
  items: Array<{
    id: number
    provider_id: number
    provider_name: string
    upstream_model: string
    missing_streak: number
    last_seen_at: string | null
    route_id: number | null
    route_alias: string
    groups: Array<{ id: number; name: string }>
  }>
}

interface CleanupOptions {
  catalog: ReturnType<typeof useModelCatalog>
  load: Load
  cleanupOpen: Ref<boolean>
  showNotice: (message: () => string) => void
  failures: Ref<Notice[]>
}

export function useCleanup({ catalog, load, cleanupOpen, showNotice, failures }: CleanupOptions) {
  const { openModels, loadModels, showModelNotice } = catalog
  const cleanupProvider = ref<Provider | null>(null)
  const cleanupPreview = ref<CleanupPreview | null>(null)
  const cleanupProviderGroups = computed(() => {
    const groups = new Map<number, { id: number; name: string; items: CleanupPreview['items'] }>()
    for (const item of cleanupPreview.value?.items ?? []) {
      let group = groups.get(item.provider_id)
      if (!group) {
        group = { id: item.provider_id, name: item.provider_name, items: [] }
        groups.set(item.provider_id, group)
      }
      group.items.push(item)
    }
    const compareNames = (a: string, b: string) => a.localeCompare(b, 'zh-CN', { numeric: true, sensitivity: 'base' })
    for (const group of groups.values()) {
      group.items.sort((a, b) => compareNames(a.upstream_model, b.upstream_model) || a.id - b.id)
    }
    return [...groups.values()].sort((a, b) => compareNames(a.name, b.name) || a.id - b.id)
  })
  const cleanupLoading = ref(false)
  const cleanupSaving = ref(false)
  const cleanupError = noticeRef()
  let cleanupLoadSequence = 0
  let left = false

  onBeforeUnmount(() => {
    left = true
    cleanupProvider.value = null
  })

  async function refreshCleanup() {
    if (!cleanupOpen.value || cleanupSaving.value) return
    const sequence = ++cleanupLoadSequence
    const providerID = cleanupProvider.value?.id ?? 0
    cleanupPreview.value = null
    cleanupError.value = ''
    cleanupLoading.value = true
    try {
      const preview = await api<CleanupPreview>(`/provider-model-cleanup?provider_id=${providerID}`)
      if (cleanupOpen.value && sequence === cleanupLoadSequence) cleanupPreview.value = preview
    } catch (reason) {
      if (cleanupOpen.value && sequence === cleanupLoadSequence) cleanupError.value = errorNotice(reason)
    } finally {
      if (sequence === cleanupLoadSequence) cleanupLoading.value = false
    }
  }

  async function openCleanup(provider: Provider | null = null) {
    if (cleanupSaving.value || running.size) return
    cleanupProvider.value = provider
    // Replace the model dialog so Escape and scroll locking belong to one modal.
    modelsFor.value = null
    void loadModels()
    cleanupOpen.value = true
    await refreshCleanup()
  }

  async function closeCleanup() {
    if (cleanupSaving.value) return
    ++cleanupLoadSequence
    cleanupOpen.value = false
    cleanupLoading.value = false
    cleanupPreview.value = null
    if (cleanupProvider.value) await openModels(cleanupProvider.value, true)
  }

  async function confirmCleanup() {
    const preview = cleanupPreview.value
    if (!cleanupOpen.value || !preview || !preview.items.length || cleanupLoading.value || cleanupSaving.value) return
    const affected = [...new Set(preview.items.map((item) => item.provider_id))]
    if (affected.some(busy)) return
    cleanupSaving.value = true
    cleanupError.value = ''
    await withProviders(affected, 'cleanup', async ({ write, refresh }) => {
      try {
        const result = await write(() => api<CleanupPreview>('/provider-model-cleanup', {
          method: 'POST',
          body: jsonBody({ provider_id: preview.provider_id, preview_token: preview.preview_token, confirm: true }),
        }), {
          removes: ({ items }) => {
            const deleted = new Set(items.map((item) => item.id))
            return (rows) => rows.filter((row) => !deleted.has(row.id))
          },
        })
        cleanupOpen.value = false
        cleanupPreview.value = null
        const counts = { models: result.model_count, routes: result.route_count, memberships: result.membership_count }
        const message = () => t('cleaned', counts)
        showNotice(message)
        if (cleanupProvider.value) {
          await Promise.all([openModels(cleanupProvider.value, true), load()])
          showModelNotice(message)
        } else await refresh(load)
      } catch (reason) {
        if (!refused(reason)) await refresh(load)
        const feedback = errorNotice(reason)
        if (left) failures.value.push(() => t('cleanupFailure', { reason: noticeText(feedback) }))
        cleanupError.value = feedback
        // A stale or uncertain result always needs a fresh preview before retrying.
        cleanupPreview.value = null
      } finally {
        cleanupSaving.value = false
      }
    })
  }

  return {
    cleanupOpen, cleanupProvider, cleanupPreview, cleanupProviderGroups, cleanupLoading,
    cleanupSaving, cleanupError, refreshCleanup, openCleanup, closeCleanup, confirmCleanup,
  }
}
