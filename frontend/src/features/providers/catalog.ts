import { providerText as t } from '../../i18n/messages/providers.ts'
import { computed, onBeforeUnmount, ref, watch, type Ref } from 'vue'
import { api, jsonBody } from '../../api.ts'
import { merged, outcome, refused, upserted, useRecords } from '../../editor.ts'
import { noticeRef, noticeText, type Notice } from '../../i18n/notice.ts'
import { errorNotice, unwrapItems } from '../../format.ts'
import { normalizeRoutes } from '../../normalize.ts'
import { busy, modelsFor, rereadModels, withProviders, type Load } from '../../providerWork.ts'
import type { DiscoveredModel, Provider, Route } from '../../types.ts'
import type { createPayload } from '../routes/routeForm.ts'
import { removeRouteOrModel } from '../routes/writes.ts'

// Resolve notices on display so changing language never repeats a model operation.
export function useProviderNotice() {
  const render = ref<(() => string) | undefined>()
  const text = computed(() => render.value?.() ?? '')
  const show = (message?: () => string) => { render.value = message }
  return { text, show }
}

interface CatalogOptions {
  providers: Ref<Provider[]>
  routes: Ref<Route[] | null>
  load: Load
  error: Ref<string>
  failures: Ref<Notice[]>
  fail: (what: () => string, reason: unknown) => void
  cleanupOpen: Ref<boolean>
}

// Keep the list and draft for the lifetime of ProvidersPage, including the
// interval when the cleanup dialog temporarily replaces the catalog.
export function useModelCatalog({ providers, routes, load, error, failures, fail, cleanupOpen }: CatalogOptions) {
  // The models of `modelsFor`, and the dialog that enables one of them.
  const {
    rows: models, loading: modelLoading, loadError: modelError, load: loadModels,
    editing: enabling, failures: enableFailures, locked: modelLocked, open: openEnabling, close: closeEnabling, submit: submitEnabling, clear: clearModels,
  } = useRecords<DiscoveredModel>('models', (_, list) => modelsFor.value ? [
    api<unknown>(`/providers/${modelsFor.value.id}/models`).then((payload) => list(unwrapItems<DiscoveredModel>(payload).filter((item) => typeof item === 'object'))),
  ] : [], (model) => modelsFor.value?.id === model.provider_id)
  // As it is listed now: the dialog tells when it was synced, or why it was not.
  const shownProvider = computed(() => providers.value.find((item) => item.id === modelsFor.value?.id) ?? modelsFor.value)
  const { text: modelNotice, show: showModelNotice } = useProviderNotice()
  // The model that was to be enabled, but has a route already.
  const enabledBefore = ref<number | null>(null)
  // Counts the openings of the model dialog, which may be closed and opened again for one provider.
  let modelVisit = 0
  let left = false
  const manualModel = ref('')
  const modelSearch = ref('')
  // An operator can type a new draft with the same text while the POST is pending.
  let modelEdits = 0
  let searchEdits = 0
  watch(manualModel, () => { modelEdits++ }, { flush: 'sync' })
  watch(modelSearch, () => { searchEdits++ }, { flush: 'sync' })
  const shownModels = computed(() => models.value.filter((model) => model.upstream_model.toLowerCase().includes(modelSearch.value.toLowerCase())))
  const detailProbeError = noticeRef()
  const detailProbeWarning = computed(() => detailProbeError.value ? t('probeWarning', { reason: detailProbeError.value }) : '')

  onBeforeUnmount(() => {
    left = true
    modelsFor.value = null
  })

  async function openModels(provider: Provider, keepInput = false) {
    if (modelsFor.value?.id !== provider.id) {
      modelVisit += 1
      if (!keepInput) manualModel.value = modelSearch.value = ''
      clearModels()
      showModelNotice()
      enabledBefore.value = null
    }
    modelsFor.value = provider
    await loadModels()
  }

  async function addManualModel() {
    const provider = modelsFor.value
    const model = manualModel.value.trim()
    if (!provider || !model) return
    const visit = modelVisit
    const submitted = modelEdits
    const filter = searchEdits
    error.value = ''
    await withProviders([provider.id], 'add', async ({ write, refresh }) => {
      try {
        await write(() => api(`/providers/${provider.id}/models`, { method: 'POST', body: jsonBody({ model }) }))
      } catch (reason) {
        if (!refused(reason)) await refresh(load)
        fail(() => t('addFailure', { model }), reason)
        return
      }
      if (!left && visit === modelVisit && modelsFor.value?.id === provider.id && submitted === modelEdits) {
        manualModel.value = ''
        if (filter === searchEdits) modelSearch.value = '' // reveal the new model unless a new search has begun
      }
      await refresh(load)
    })
  }

  async function openEnableModel(model: DiscoveredModel) {
    const provider = modelsFor.value
    if (!provider) return
    const visit = modelVisit
    const closed = () => left || modelsFor.value === null || visit !== modelVisit
    let warning: Notice = ''
    const ended = await withProviders([provider.id], `probe ${model.id}`, async ({ refresh }) => {
      const told = outcome<DiscoveredModel>('models')
      try {
        const found = await api<DiscoveredModel>(`/providers/${provider.id}/models/${model.id}/refresh-metadata`, { method: 'POST', body: jsonBody({}) })
        // It may have been given a route by another window.
        if (!told((row) => (row.id === found.id ? merged(row, { ...found, route: found.route }) : row))) await refresh()
      } catch (reason) {
        warning = errorNotice(reason)
      }
      return true
    })
    const selected = models.value.find((row) => row.id === model.id)
    if (!ended || closed() || !selected || modelLocked(selected.id)) return
    if (selected.route) {
      showModelNotice()
      enabledBefore.value = selected.id
      return
    }
    detailProbeError.value = warning
    openEnabling(selected)
  }

  // Why the model in the dialog cannot be enabled, whatever is typed there.
  const enablingBlock = computed(() => {
    const model = enabling.value?.record
    if (!model || enabling.value?.saving) return null
    const row = models.value.find((item) => item.id === model.id)
    if (!row) return () => t('noLongerListed')
    if (modelLocked(model.id)) return () => t('statusUnknown')
    const route = row.route
    return route ? () => t('alreadyEnabled', { alias: route.route_alias }) : null
  })

  // Follows the list, where the route may be renamed or gone later.
  const enabledNotice = computed(() => {
    const row = models.value.find((item) => item.id === enabledBefore.value)
    return row?.route && !modelLocked(row.id) ? t('enabledAs', { model: row.upstream_model, alias: row.route.route_alias }) : ''
  })

  async function enableModel(payload: ReturnType<typeof createPayload>) {
    const model = enabling.value?.record
    if (!model || enablingBlock.value || modelLoading.value) return
    await withProviders([model.provider_id], 'enable', async ({ write, refresh }) => {
      let refusal = true
      const created = await submitEnabling(payload.route_alias, () => write(
        async () => normalizeRoutes({ items: [await api<unknown>('/routes', { method: 'POST', body: jsonBody(payload) })] })[0] as Route | undefined,
        { sets: (route) => (row) => (route?.id && row.id === model.id && !row.route ? { ...row, route } : row) },
      ).catch((reason: unknown) => {
        refusal = refused(reason)
        throw reason
      }))
      if (!created) {
        if (!refusal) await refresh(load)
        return
      }
      if (routes.value) routes.value = upserted(routes.value, created.answer)
      await refresh(load, () => t('enabled'))
    })
  }

  async function removeModel(model: DiscoveredModel, deleteRecord: boolean) {
    const provider = modelsFor.value
    if (!provider || model.provider_id !== provider.id || modelLocked(model.id) || modelLoading.value || busy(provider.id) || cleanupOpen.value) return
    if (!deleteRecord && !model.route) return
    const message = deleteRecord
      ? t('removePrompt', { model: model.upstream_model })
      : t('disablePrompt', { model: model.upstream_model, alias: model.route!.route_alias })
    if (!window.confirm(message)) return
    modelError.value = ''
    showModelNotice()
    try {
      if (!await removeRouteOrModel({ model, deleteRecord, load })) return
    } catch (reason) {
      const feedback = errorNotice(reason)
      const name = model.upstream_model
      if (modelsFor.value?.id === provider.id) modelError.value = feedback
      else failures.value.push(() => t(deleteRecord ? 'removeFailure' : 'disableFailure', { model: name, reason: noticeText(feedback) }))
      return
    }
    if (modelsFor.value?.id === provider.id) {
      const name = model.upstream_model
      showModelNotice(() => t(deleteRecord ? 'removed' : 'disabled', { model: name }))
    }
  }

  function retryEnabling() {
    const model = enabling.value?.record
    if (model) return Promise.all([rereadModels([model.provider_id]), load()])
  }

  return {
    modelsFor, models, shownProvider, modelNotice, showModelNotice, modelLoading, modelError, loadModels, modelLocked,
    manualModel, modelSearch, shownModels, openModels, addManualModel, removeModel,
    enabling, enableFailures, closeEnabling, openEnableModel, enableModel, retryEnabling,
    enablingBlock, enabledNotice, detailProbeWarning,
  }
}
