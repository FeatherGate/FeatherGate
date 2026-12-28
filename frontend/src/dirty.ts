import { computed, ref } from 'vue'

// Text that is equal when two states mean the same: a number input turns "14" into 14, an object
// may list its keys in another order, and so may the arrays named in `unordered`.
function snapshot(state: unknown, unordered: string[]) {
  return JSON.stringify(state, (key, value: unknown) => {
    if (typeof value === 'number') return String(value)
    if (Array.isArray(value)) return unordered.includes(key) ? [...value].sort() : value
    if (value && typeof value === 'object') return Object.fromEntries(Object.entries(value).sort(([a], [b]) => (a < b ? -1 : 1)))
    return value
  })
}

// Whether a form differs from what it held when the dialog was opened.
export function useDirty(state: () => unknown, unordered: string[] = []) {
  const opened = ref(snapshot(state(), unordered))
  return {
    dirty: computed(() => snapshot(state(), unordered) !== opened.value),
    markClean: () => { opened.value = snapshot(state(), unordered) },
  }
}
