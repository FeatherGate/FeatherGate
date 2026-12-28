import { routeText as t } from '../../i18n/messages/routes.ts'
import { api, jsonBody } from '../../api.ts'
import { revisionHeaders } from '../../revisionHeaders.ts'
import { change, outcome, refused, type useRecords } from '../../editor.ts'
import { normalizeRoutes } from '../../normalize.ts'
import { rereadModels, withProviders, type Load } from '../../providerWork.ts'
import type { DiscoveredModel, Route } from '../../types.ts'
import type { updatePayload } from './routeForm.ts'

type Editor = ReturnType<typeof useRecords<Route>>

function mayHaveChanged(reason: unknown) {
  const status = (reason as { status?: number } | null)?.status
  return !refused(reason) || status === 409 || status === 404
}

// A write may outlive RoutesPage. Lock the model's old copy before reloading
// so a failed or overtaken read cannot leave a stale delete button enabled.
function invalidateRouteModel(route: Route) {
  change<DiscoveredModel>('models', (rows, doubt) => {
    for (const row of rows) {
      if (row.route?.id === route.id || row.id === route.provider_model_id) doubt(row.id)
    }
    return rows
  })
}

export async function saveRoute(route: Route, payload: ReturnType<typeof updatePayload>, { submit, load }: Pick<Editor, 'submit' | 'load'>) {
  const told = outcome<DiscoveredModel>('models')
  const saved = await submit(route.route_alias, async () => {
    try {
      const answer = await api<unknown>(`/routes/${route.id}`, { method: 'PATCH', body: jsonBody({ revision: route.revision, ...payload }) })
      const [stored] = normalizeRoutes([answer])
      if (stored?.id !== route.id || !stored.revision) throw new TypeError(t('unconfirmed'))
      return stored
    } catch (reason) {
      if (mayHaveChanged(reason)) {
        invalidateRouteModel(route)
        void rereadModels([route.provider_id])
      }
      throw reason
    }
  })
  if (!saved) return
  const stored = saved.answer
  saved.adopt(stored)
  told((row) => (row.route?.id === route.id && row.route.revision !== stored.revision ? { ...row, route: { ...row.route, ...stored } } : row))
  await Promise.all([load(() => t('saved')), rereadModels([route.provider_id])])
}

// A model owns its counter updates. Its nested route is only the snapshot
// confirmed by the user. The Routes page owns a different list and error UI.
type Removal =
  | { route: Route; discard: Editor['discard'] }
  | { model: DiscoveredModel; deleteRecord: boolean; load: Load }

export function removeRouteOrModel(target: Removal) {
  const model = 'model' in target ? target.model : undefined
  const owner = 'model' in target ? target.model.provider_id : target.route.provider_id
  return withProviders([owner], model ? `remove ${model.id}` : 'route', async ({ write, refresh }) => {
    const deleteRoute = (route: Route) => write(() => {
      const scope = model ? `&provider_model_id=${model.id}` : ''
      return api(`/routes/${route.id}?confirm=true${scope}`, {
        method: 'DELETE', headers: revisionHeaders(route.revision, 'Route'),
      })
    }, {
      // A different route may already have replaced this one.
      removes: () => (rows) => rows.map((row) => row.route?.id === route.id ? { ...row, route: null } : row),
    }).catch((reason: unknown) => {
      if (refused(reason) && mayHaveChanged(reason)) invalidateRouteModel(route)
      throw reason
    })

    if ('route' in target) {
      const { route, discard } = target
      await discard(route, route.route_alias, () => deleteRoute(route))
      await refresh()
    } else {
      const { model, deleteRecord, load } = target
      try {
        if (deleteRecord) {
          await write(() => api(`/providers/${owner}/models/${model.id}?confirm=true`, { method: 'DELETE' }), {
            removes: () => (rows) => rows.filter((row) => row.id !== model.id),
          })
        } else if (model.route) await deleteRoute(model.route)
        else return false
      } catch (reason) {
        if (mayHaveChanged(reason)) await refresh(load)
        throw reason
      }
      await refresh(load)
    }
    return true
  })
}
