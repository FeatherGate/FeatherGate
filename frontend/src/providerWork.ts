import { reactive, ref } from 'vue'
import { change, EVERY, isShown, outcome, refused, refreshShown, relating, reload, type Change } from './editor.ts'
import type { Notice } from './i18n/notice.ts'
import type { DiscoveredModel, Provider } from './types'

// What is being done to the models and routes of each provider, from whichever page. One thing at a
// time, until its result is shown: answers that cross each other cannot be told apart by age.
export const running = reactive(new Map<number, string>())

// The provider whose models are shown, by the page that is open now.
export const modelsFor = ref<Provider | null>(null)

export const busy = (id: number) => running.has(id) || running.has(EVERY)

export type Load = (done?: Notice) => Promise<void>

// Specify the owners once. Registration, invalidation and the final model read
// must use the same ids as the lock, even if the user changes pages meanwhile.
export async function withProviders<R>(ids: number[], what: string, work: (scope: ProviderWork) => Promise<R>): Promise<R | undefined> {
  if (ids.includes(EVERY) ? running.size : ids.some(busy)) return undefined
  ids.forEach((id) => running.set(id, what))
  try {
    return await work({
      write: (request, result) => changing(ids, request, result),
      refresh: (load, done) => Promise.all([rereadModels(ids), load?.(done)]),
    })
  } finally { ids.forEach((id) => running.delete(id)) }
}

interface ProviderWork {
  write<R>(request: () => Promise<R>, result?: Result<R>): Promise<R>
  refresh(load?: Load, done?: Notice): Promise<unknown>
}

export function changingAll<R>(what: 'sync' | 'import', request: () => Promise<R>) {
  return withProviders([EVERY], what, async ({ write, refresh }) => {
    try {
      return { answer: await write(request) }
    } finally {
      await Promise.all([refreshShown(what === 'sync' ? 'providers' : undefined), refresh()])
    }
  })
}

// The list of another provider's models has nothing to do with a change.
export async function rereadModels(ids: number[]) {
  const id = modelsFor.value?.id
  if (id !== undefined && isShown('models') && (ids.includes(id) || ids.includes(EVERY))) await reload('models')
}

interface Result<R> {
  // What is gone for good.
  removes?: (answer: R) => Change<DiscoveredModel>
  // What the answer tells about a model, see `outcome`.
  sets?: (answer: R) => (row: DiscoveredModel) => DiscoveredModel
}

// Runs a write that changes the models or routes of providers. Without a `result`, or an answer,
// what it did to the models listed is unknown until they are read again.
async function changing<R>(ids: number[], request: () => Promise<R>, { removes, sets }: Result<R> = {}): Promise<R> {
  const told = outcome<DiscoveredModel>('models')
  const unknown: Change<DiscoveredModel> = (rows, doubt) => {
    rows.forEach((row) => { if (ids.includes(row.provider_id) || ids.includes(EVERY)) doubt(row.id) })
    return rows
  }
  try {
    const answer = await relating('providers', ids, request)
    if (sets) told(sets(answer))
    else change('models', removes ? removes(answer) : unknown)
    return answer
  } catch (reason) {
    if (!refused(reason)) change('models', unknown)
    throw reason
  }
}
