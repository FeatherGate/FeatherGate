import { shallowRef } from 'vue'
import type { DownstreamKey } from './types'

interface Secret {
  id: number
  title: string
  value: string
}

// Keys the gateway shows once. They wait here, in memory only, until they are put away, so that
// leaving the page before the answer arrives does not lose them.
export const secrets = shallowRef<readonly Secret[]>([])

let login = 0
let writes = 0
// When a key was last rotated or deleted here, counted in such writes.
const voided = new Map<number, number>()

export function forgetSecrets() {
  login += 1
  secrets.value = []
}

// The key was rotated or deleted: what was shown for it, or is still to arrive, works no more.
export function voidSecrets(id: number) {
  voided.set(id, ++writes)
  secrets.value = secrets.value.filter((secret) => secret.id !== id)
}

// Taken when a key is created or rotated, and called with the answer.
export function secretKeeper() {
  const own = login
  const began = writes
  return (id: number, title: string, value: string, rotated = false) => {
    // Answers that arrive after signing out belong to nobody any more.
    if (own !== login || (voided.get(id) ?? 0) > began) return
    if (rotated) voidSecrets(id)
    secrets.value = [...secrets.value, { id, title, value }]
  }
}

// Taken before the keys are read, and called with them. A key may also have been rotated or deleted
// elsewhere, or here without an answer. What is shown by now is older than this list, so it works
// only if the list still has it.
export function secretCheck() {
  const shown = secrets.value
  return (keys: DownstreamKey[]) => {
    const works = ({ id, value }: Secret) => keys.some((key) => key.id === id && value.startsWith(key.display_prefix ?? '') && value.endsWith(key.last4 ?? ''))
    secrets.value = secrets.value.filter((secret) => !shown.includes(secret) || works(secret))
  }
}
