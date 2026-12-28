import { onBeforeUnmount } from 'vue'

// One owner for a replaceable GET or a group of related GETs. Check the signal
// before committing results, even if fetch already delivered a response.
export function useLatestRead() {
  let current: AbortController | undefined
  const cancel = () => current?.abort()
  onBeforeUnmount(cancel)
  function start() {
    cancel()
    current = new AbortController()
    return current.signal
  }
  return { start, cancel }
}
