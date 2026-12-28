import { computed, shallowRef } from 'vue'

// Delayed notifications interpolate immutable display values at render time.
// Avoid retaining HTTP response objects, forms or secrets in message queues.
export type Notice = string | (() => string)
export const noticeText = (notice?: Notice) => typeof notice === 'function' ? notice() : notice ?? ''

export function noticeRef() {
  const source = shallowRef<Notice>('')
  return computed<string, Notice>({
    get: () => noticeText(source.value),
    set: value => { source.value = value },
  })
}
