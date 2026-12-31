import { ref } from 'vue'
import { readPreference, trySavePreference } from '../../i18n/core.ts'
import { defaultSelection, fields, type FieldId, type FieldSelection } from './columns.ts'

const preferenceKey = 'gateway.console.requestColumns'

function loadColumns(raw: string | null): FieldSelection {
  const selection = defaultSelection()
  if (!raw) return selection
  let saved: unknown
  try { saved = JSON.parse(raw) } catch { return selection }
  if (!saved || typeof saved !== 'object' || Array.isArray(saved)) return selection

  // New fields inherit their defaults. Never carry unknown keys into a future save.
  for (const { id } of fields) {
    const value = (saved as Record<string, unknown>)[id]
    if (typeof value === 'boolean') selection[id] = value
  }
  return Object.values(selection).some(Boolean) ? selection : defaultSelection()
}

export const columnSelection = ref<FieldSelection>(loadColumns(readPreference(preferenceKey)))
export const columnSaveFailed = ref(false)

// Another tab may show Settings alongside this log. Read the current value,
// since a queued event can predate a newer local choice. Never echo a write.
export function syncColumnPreference(event: StorageEvent) {
  if ((event.key !== preferenceKey && event.key !== null) || columnSaveFailed.value) return
  try {
    if (event.storageArea === window.localStorage) {
      columnSelection.value = loadColumns(event.storageArea.getItem(preferenceKey))
    }
  } catch {
    // Blocked storage leaves this tab's in-memory selection intact.
  }
}

function apply(selection: FieldSelection) {
  columnSelection.value = selection
  columnSaveFailed.value = !trySavePreference(preferenceKey, JSON.stringify(selection))
}

export function setColumn(id: FieldId, visible: boolean) {
  const next = { ...columnSelection.value, [id]: visible }
  if (Object.values(next).some(Boolean)) apply(next)
}

export function resetColumns() {
  apply(defaultSelection())
}
