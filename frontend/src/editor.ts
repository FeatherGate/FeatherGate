import { onScopeDispose, reactive, shallowRef } from 'vue'
import { errorsText as t } from './i18n/messages/errors.ts'
import { noticeText } from './i18n/notice.ts'
import { errorMessage, errorNotice } from './format.ts'
import { useRecordList, type Adopt, type Read } from './records.ts'

// Keep a single entry point for pages and cross-page writes.
export {
  change, EVERY, forgetRecords, isShown, merged, outcome, refused, refreshShown, relating, reload, upserted, type Change,
} from './records.ts'

let sessions = 0

// One opening of a dialog, for a stored record or, with null, for a new one. The record stays as
// it was when the dialog was opened, revision included, whatever the list shows by then.
export interface EditSession<T> {
  // Each opening needs a component of its own, or its form would keep the previous record's values.
  readonly key: number
  readonly record: T | null
  saving: boolean
  error: string
}

const codeOf = (reason: unknown) => (reason as { code?: unknown } | null)?.code

// Without an answer that can be read, the gateway may have done what it was asked.
function unsure(reason: unknown) {
  const { status } = (reason ?? {}) as { status?: unknown }
  return reason instanceof TypeError || (typeof status === 'number' && status < 400)
}

// `open` tells whether the draft is still on the screen.
export function saveError(reason: unknown, open: boolean): string {
  if (codeOf(reason) === 'config_conflict') return t(open ? 'conflictOpen' : 'conflictClosed')
  if (codeOf(reason) === 'provider_key_required') return t('providerKey')
  return errorMessage(reason)
}

// Answers of a request that was superseded by a later one must be dropped. Each call starts a
// request and returns whether it is still the latest.
export function latest() {
  let count = 0
  return () => {
    const own = ++count
    return () => own === count
  }
}

// The list of one kind of record and the dialog that edits one of them. The list may show only a
// part of them: `listed` tells whether a record belongs to the part shown now.
export function useRecords<T extends { id: number; revision?: string }>(kind: string, reader: Read<T> = () => [], listed: (record: T) => boolean = () => true) {
  const {
    rows, loading, loadError, load, clear, locked, failures,
    writing, doubt, removed, adoption,
  } = useRecordList(kind, reader)
  const editing = shallowRef<EditSession<T> | null>(null)

  // Whether the record was changed, by this write or another one, and has to be read again.
  const stale = (reason: unknown) => codeOf(reason) === 'config_conflict' || unsure(reason)

  type Action = 'delete' | 'save' | 'rotate' | 'reorder'
  const report = (name: string, action: Action, reason: unknown) => {
    const confirmAgain = (action === 'delete' || action === 'rotate') && codeOf(reason) === 'config_conflict'
    const outcome = unsure(reason) ? 'uncertain' : 'rejected'
    const code = codeOf(reason)
    const message = confirmAgain ? () => t('confirmAgain')
      : code === 'config_conflict' ? () => t('conflictClosed') : errorNotice(reason)
    failures.value.push(() => t(outcome, { name, action: t(action), message: noticeText(message) }))
  }

  function open(record: T | null) {
    editing.value = reactive({ key: ++sessions, record, saving: false, error: '' }) as EditSession<T>
  }

  function close() {
    editing.value = null
  }

  // A dialog left with its page can show nothing any more.
  onScopeDispose(close, true)

  // Runs one write that has no dialog. `action` says what it does, should it fail.
  async function hold(record: T, name: string, action: Action, write: (adopt: Adopt<T>) => Promise<void>) {
    const { id } = record
    if (locked(id)) return
    writing.add(id)
    try {
      await write(adoption())
    } catch (reason) {
      if (stale(reason)) doubt(id)
      void load()
      report(name, action, reason)
    } finally { writing.delete(id) }
  }

  const discard = (record: T, name: string, request: () => Promise<unknown>) => hold(record, name, 'delete', async () => {
    await request()
    removed(record)
    await load(() => t('deleted'))
  })

  // Runs to the end when the dialog is closed early, and then touches no dialog opened since.
  // Resolves to null when nothing was saved.
  async function submit<R>(name: string, request: () => Promise<R>): Promise<{ answer: R; wasOpen: boolean; adopt: Adopt<T> } | null> {
    const session = editing.value
    if (!session || session.saving) return null
    const adopt = adoption(!session.record)
    const id = session.record?.id
    session.saving = true
    session.error = ''
    if (id !== undefined) writing.add(id)
    try {
      const answer = await request()
      const wasOpen = editing.value === session
      if (wasOpen) close()
      return { answer, wasOpen, adopt }
    } catch (reason) {
      if (stale(reason)) {
        if (id !== undefined) doubt(id)
        if (!session.record || listed(session.record)) void load()
      }
      if (editing.value === session) session.error = saveError(reason, true)
      else report(name, 'save', reason)
      return null
    } finally {
      session.saving = false
      if (id !== undefined) writing.delete(id)
    }
  }

  return { rows, loading, loadError, load, editing, failures, locked, open, close, hold, discard, submit, clear }
}
