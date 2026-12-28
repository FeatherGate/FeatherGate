import { onScopeDispose, reactive, ref, type Ref } from 'vue'
import { errorsText as t } from './i18n/messages/errors.ts'
import { noticeRef, noticeText, type Notice } from './i18n/notice.ts'
import { errorNotice } from './format.ts'

// An answer without a record changes nothing; the refresh that follows shows the result.
export function upserted<T extends { id: number }>(rows: T[], saved?: T): T[] {
  if (!saved?.id) return rows
  return rows.some((row) => row.id === saved.id) ? rows.map((row) => (row.id === saved.id ? saved : row)) : [...rows, saved]
}

// The gateway answered that it did not do what it was asked.
export function refused(reason: unknown) {
  const { status } = (reason ?? {}) as { status?: unknown }
  return typeof status === 'number' && status >= 400 && status < 500
}

// Starts the requests of a page, first the one for the records. Each one shows its own answer as
// soon as it is there, unless `current` says that a later refresh has begun.
export type Read<T> = (current: () => boolean, list: (rows: T[]) => void) => Array<Promise<unknown>>

// What became known about some records without reading them. `doubt` names one that may differ from
// what is listed; nothing may start from it until it is read again.
export type Change<T> = (rows: T[], doubt: (id: number) => void, asked: number) => T[]

// What the pages know about one kind of record. It outlives them, because a write goes on when its
// page is left: a page opened meanwhile must neither repeat it nor miss its result.
//
// Answers may arrive in any order, and nothing but that order tells which one is newer. So rows
// change only through `show`, for a list that was read, and `changeRows`, for anything else, and
// - that a record is gone, which is final, holds for any list that arrives later;
// - what a write says about the state of a record is taken if no list was shown since the write
//   began. If one was, or if one asked for before the answer arrives after it, and the two differ,
//   the record is locked and read again. Until then it shows what was saved, or for what a write
//   changed besides, what was asked for later.
interface Store<T> {
  kind: string
  // How the page that shows the records reads them, if one does.
  read: Read<T> | null
  rows: Ref<T[]>
  // Reads are numbered as they start: the last one started, the last one that failed, and the last
  // one listed. `shown` tells whether any was listed since the page was opened.
  // `spare` is an earlier one that arrived while a later one is still under way.
  reads: number
  failed: number
  listed: number
  shown: boolean
  spare: { read: number; began: number; items: T[] } | null
  underWay: number
  changes: Array<{ at: number; make: Change<T> }>
  // Counts reads and changes, and tells when the list was last shown, each record last written, and
  // what it counts or refers to last changed, which its revision does not cover.
  clock: number
  readAt: number
  writtenAt: Map<number, number>
  relatedAt: Map<number, number>
  // How many writes that may change it are still unanswered.
  relating: Map<number, number>
  loading: Ref<boolean>
  loadError: ReturnType<typeof noticeRef>
  // Writes that failed without a dialog, or after theirs was closed, until they are dismissed.
  failures: Ref<Notice[]>
  // Rows being written, or known to be outdated, show values nothing may start from.
  writing: Set<number>
  outdated: Set<number>
}

// Stands for all records where an id is expected.
export const EVERY = 0

let stores = new Map<string, unknown>()

// For signing out. Writes still under way keep the stores they began with, which nobody sees.
export function forgetRecords() {
  stores = new Map()
}

function storeOf<T>(kind: string): Store<T> {
  const found = stores.get(kind) as Store<T> | undefined
  if (found) return found
  const created: Store<T> = {
    kind, read: null, rows: ref([]) as Ref<T[]>, reads: 0, failed: 0, listed: 0, shown: false, spare: null, underWay: 0, changes: [],
    clock: 0, readAt: 0, writtenAt: new Map(), relatedAt: new Map(), relating: new Map(), loading: ref(false), loadError: noticeRef(), failures: ref([]),
    writing: reactive(new Set<number>()), outdated: reactive(new Set<number>()),
  }
  stores.set(kind, created)
  return created
}

function related<T>(store: Store<T>, id: number, began: number) {
  return [id, EVERY].some((which) => (store.relating.get(which) ?? 0) > 0 || (store.relatedAt.get(which) ?? 0) > began)
}

// `again` is for lists that arrive later, though asked for before, if it differs. It is told when.
function changeRows<T>(store: Store<T>, make: Change<T>, again = make) {
  store.rows.value = make(store.rows.value, (id) => store.outdated.add(id), store.clock)
  const at = ++store.clock
  if (store.underWay) store.changes.push({ at, make: again })
}

// For what is final, such as that a record is gone: ids are never given again.
export const change = <T>(kind: string, make: Change<T>) => changeRows(storeOf<T>(kind), make)

// Taken when a write starts, and called with the state its answer tells of records, which is the
// row itself where they agree. Tells whether that could be taken, or else they must be read again.
export function outcome<T extends { id: number }>(kind: string) {
  const store = storeOf<T>(kind)
  const began = store.clock
  return (state: (row: T) => T): boolean => {
    // After signing out and in again, nothing here tells what was read before it.
    const shown = storeOf<T>(kind)
    const isLatest = ({ id }: T) => shown === store && store.readAt <= began && (store.writtenAt.get(id) ?? 0) <= began
    const differing = shown.rows.value.filter((row) => state(row) !== row)
    const certain = differing.every(isLatest)
    const lockDiffering: Change<T> = (rows, doubt) => {
      rows.forEach((row) => { if (state(row) !== row) doubt(row.id) })
      return rows
    }
    const take: Change<T> = (rows) => rows.map(state)
    changeRows(shown, certain ? take : lockDiffering, (rows, doubt, asked) => {
      lockDiffering(rows, doubt, asked)
      return shown === store && asked <= began ? rows.map(state) : rows
    })
    if (certain) differing.forEach((row) => shown.writtenAt.set(row.id, shown.clock))
    return certain
  }
}

// The row itself, if it has these values already.
export function merged<T extends object>(row: T, values: Partial<T>): T {
  const same = (Object.keys(values) as Array<keyof T>).every((key) => JSON.stringify(row[key]) === JSON.stringify(values[key]))
  return same ? row : { ...row, ...values }
}

// Tells whether some of it has to be read again.
function show<T>(store: Store<T>, { read, began, items }: NonNullable<Store<T>['spare']>) {
  store.outdated.clear()
  store.rows.value = store.changes.filter(({ at }) => at > began).reduce((rows, { make }) => make(rows, (id) => store.outdated.add(id), began), items)
  store.listed = read
  store.shown = true
  store.spare = null
  store.readAt = ++store.clock
  return store.outdated.size > 0
}

// A list that was overtaken by a read which failed is better than none, but than nothing else: of
// two that were under way together, the one asked for later may still be the older one.
function showSpare<T>(store: Store<T>) {
  if (store.spare && !store.shown && store.failed === store.reads) show(store, store.spare)
}

// Forgets the rows, and every read under way.
function clearRows<T>(store: Store<T>) {
  store.rows.value = []
  store.listed = ++store.reads
  store.shown = false
  store.spare = null
  store.readAt = ++store.clock
}

// `done` names a change that was stored before this refresh. If no page shows these records any
// more, the change may matter to those shown now.
async function readRows<T>(store: Store<T>, done: Notice = ''): Promise<void> {
  if (!store.read) return refreshShown(store.kind)
  const own = ++store.reads
  const began = ++store.clock
  const current = () => own === store.reads
  let doubtful = false
  store.loading.value = true
  store.loadError.value = ''
  store.underWay += 1
  const [records, ...others] = store.read(current, (items) => {
    if (current()) doubtful = show(store, { read: own, began, items })
    else if (own > store.listed && own > (store.spare?.read ?? 0)) {
      store.spare = { read: own, began, items }
      showSpare(store)
    }
  })
  const fail = (reason: unknown) => {
    if (!current() || store.loadError.value) return
    const message = errorNotice(reason)
    store.loadError.value = done ? () => t('refresh', { done: noticeText(done), message: noticeText(message) }) : message
  }
  await Promise.all([
    Promise.resolve(records).catch((reason: unknown) => {
      fail(reason)
      if (!current()) return
      store.failed = own
      showSpare(store)
    }).finally(() => {
      store.underWay -= 1
      // Whatever is read from now on includes them.
      if (!store.underWay) store.changes = []
    }),
    ...others.map((request) => request.catch(fail)),
  ])
  if (!current()) return
  store.loading.value = false
  if (doubtful && store.read !== null) await readRows(store, done)
}

export const isShown = (kind: string) => Boolean(storeOf(kind).read)
export const reload = (kind: string) => readRows(storeOf(kind))

// Which other records tell something about those of a kind, or belong to them. The models belong to
// one provider, see providerWork.ts.
const RELATED: Record<string, string[]> = { providers: ['routes', 'groups'], routes: ['providers', 'groups'], models: ['providers', 'routes', 'groups'] }

// Reads whatever the page open now lists, after a write to records of `kind`, or by default to any.
export async function refreshShown(kind?: string) {
  await Promise.all([...stores.keys()].filter((shown) => shown !== 'models' && isShown(shown)).map((shown) => {
    if (!kind || shown === kind || RELATED[kind]?.includes(shown)) change<{ id: number }>(shown, doubtAll)
    return reload(shown)
  }))
}

function doubtOne<T>(id: number): Change<T> {
  return (rows, doubt) => {
    doubt(id)
    return rows
  }
}

const doubtAll: Change<{ id: number }> = (rows, doubt) => {
  rows.forEach((row) => doubt(row.id))
  return rows
}

// Runs a write that changes what records of this kind count or refer to, from whichever page. An
// answer about them that crosses it tells nothing about that, unless the write was refused.
export async function relating<R>(kind: string, ids: number[], request: () => Promise<R>): Promise<R> {
  const store = storeOf(kind)
  const count = (by: number) => ids.forEach((id) => store.relating.set(id, (store.relating.get(id) ?? 0) + by))
  const changed = () => {
    const shown = storeOf(kind)
    ids.forEach((id) => shown.relatedAt.set(id, ++shown.clock))
  }
  count(1)
  try {
    const answer = await request()
    changed()
    return answer
  } catch (reason) {
    if (!refused(reason)) changed()
    throw reason
  } finally { count(-1) }
}

export type Adopt<T> = (saved?: T, merge?: (row: T | undefined, saved: T) => T) => void

// Each page attaches its reader to the shared list. Writes keep their original store
// even after the reader is detached or a new sign-in replaces the store.
export function useRecordList<T extends { id: number; revision?: string }>(kind: string, reader: Read<T>) {
  const store = storeOf<T>(kind)
  const { rows, loading, loadError, failures, writing, outdated } = store
  const locked = (id: number) => writing.has(id) || outdated.has(id)

  store.read = reader
  clearRows(store)
  loadError.value = ''
  outdated.clear()
  onScopeDispose(() => { if (store.read === reader) store.read = null }, true)

  const load = (done: Notice = '') => readRows(store, done)
  const clear = () => clearRows(store)
  const doubt = (id: number) => changeRows(store, doubtOne<T>(id))

  function removed(record: T) {
    // Final, so it holds after signing in again, too.
    const shown = storeOf<T>(kind)
    changeRows(shown, (items) => items.filter((row) => row.id !== record.id))
    shown.writtenAt.set(record.id, shown.clock)
  }

  // Taken when a write starts, and called with its answer before the list is read again. Revisions
  // tell only whether two states are the same, not which is newer: a record may even return to an
  // earlier one. So an answer is listed only if nothing else became known about its record meanwhile,
  // or if it is the state listed, whose counts it may bring up to date. Otherwise the record waits for
  // the list to be read again. `merge` may keep what the row shown knows better. A list without the
  // record is older than it, if it `isNew`, or else tells that it was deleted.
  function adoption(isNew = false): Adopt<T> {
    const began = store.clock
    return (saved, merge = (_, answer) => answer) => {
      if (!saved?.id) return
      const { id } = saved
      const find = (items: T[]) => items.find((item) => item.id === id)
      const isSame = (row?: T) => row?.revision !== undefined && row.revision === saved.revision
      const put = (items: T[]) => upserted(items, merge(find(items), saved))
      const row = find(rows.value)
      const superseded = (store.writtenAt.get(id) ?? 0) > began
      const recounted = related(store, id, began)
      if (isSame(row) && recounted) return
      const listed = isSame(row) || (store.readAt <= began && !superseded)
      changeRows(store, listed ? put : doubtOne<T>(id), (items, doubt) => {
        const same = isSame(find(items))
        if (!same) doubt(id)
        return superseded || (same && recounted) || !(isNew || find(items)) ? items : put(items)
      })
      if (listed) store.writtenAt.set(id, store.clock)
    }
  }

  return { rows, loading, loadError, load, clear, locked, failures, writing, doubt, removed, adoption }
}
