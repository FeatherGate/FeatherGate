import { onBeforeUnmount, onMounted, ref, shallowRef, watch, type Ref } from 'vue'
import { api, ApiError } from '../../api.ts'
import { useLatestRead } from '../../useLatestRead.ts'

const optionalMetrics = [
  'single_request_bytes', 'pressure_gc', 'go_limit_bytes', 'host_bytes', 'cgroup_bytes', 'rss_bytes', 'working_bytes', 'held_bytes', 'reserved_bytes',
  'response_bytes', 'peak_response_bytes', 'peak_bytes', 'queue_bytes', 'last_high_ms', 'uploading', 'decoding',
  'executing', 'probing', 'canceling', 'peak_active', 'peak_waiting', 'admitted', 'rejected', 'too_large',
  'timed_out', 'canceled', 'waited', 'wait_us', 'max_wait_us',
] as const

export type MemorySnapshot = {
  memory_limit_mib: number
  limit_bytes: number
  source: 'manual' | 'host' | 'cgroup' | 'fallback'
  clamped: boolean
  pressure_percent: number
  state: 'normal' | 'elevated' | 'high' | 'critical'
  committed_bytes: number
  active: number
  waiting: number
} & Partial<Record<typeof optionalMetrics[number], number>>

export function validMemoryLimit(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value) && (value === 0 || (value >= 32 && value <= 1_048_576))
}

export const validMemoryDraft = (value: unknown) => value === '' || (validMemoryLimit(value) && value !== 0)

const count = (value: unknown): value is number => typeof value === 'number' && Number.isInteger(value) && value >= 0

// A malformed status cannot disable editing or be mistaken for zero activity.
export function readMemorySnapshot(data: unknown): MemorySnapshot | null {
  if (!data || typeof data !== 'object' || Array.isArray(data)) return null
  const s = data as Partial<MemorySnapshot>
  if (!validMemoryLimit(s.memory_limit_mib) || !count(s.limit_bytes) || s.limit_bytes === 0
    || !['manual', 'host', 'cgroup', 'fallback'].includes(s.source ?? '') || typeof s.clamped !== 'boolean'
    || !['normal', 'elevated', 'high', 'critical'].includes(s.state ?? '')
    || typeof s.pressure_percent !== 'number' || !Number.isFinite(s.pressure_percent) || s.pressure_percent < 0
    || !count(s.committed_bytes) || !count(s.active) || !count(s.waiting)
    || optionalMetrics.some(key => s[key] !== undefined && !count(s[key]))) return null
  return s as MemorySnapshot
}

// Settings GET/PATCH supplies an initial snapshot. Poll only the lightweight
// status endpoint, which never owns the form draft or its configuration revision.
export function useMemoryStatus(initial: Readonly<Ref<MemorySnapshot | null>>, enabled: () => boolean) {
  const memory = shallowRef(initial.value)
  const memoryStale = ref(false)
  const memoryUnsupported = ref(false)
  const read = useLatestRead()
  let mounted = false
  let timer: number | undefined

  const visible = () => mounted && enabled() && !document.hidden
  function pause() {
    window.clearTimeout(timer)
    read.cancel()
  }
  function schedule() {
    if (visible() && !memoryUnsupported.value) timer = window.setTimeout(refreshMemory, 5000)
  }
  async function refreshMemory() {
    if (!visible()) return
    window.clearTimeout(timer)
    const signal = read.start()
    try {
      const next = readMemorySnapshot(await api<unknown>('/system/memory', { signal }))
      if (signal.aborted) return
      memoryUnsupported.value = false
      memoryStale.value = next === null
      if (next) memory.value = next
    } catch (error) {
      if (signal.aborted) return
      memoryUnsupported.value = error instanceof ApiError && error.status === 404
      memoryStale.value = true
    } finally {
      if (!signal.aborted) schedule()
    }
  }

  function resume() {
    pause()
    if (visible()) void refreshMemory()
  }
  watch([initial, enabled], ([snapshot], [previous]) => {
    pause()
    if (snapshot !== previous || snapshot === null) {
      memoryUnsupported.value = false
      if (snapshot) {
        memory.value = snapshot
        memoryStale.value = false
        schedule()
        return
      }
      if (!enabled()) memory.value = null
      memoryStale.value = memory.value !== null
    }
    if (visible()) void refreshMemory()
  })
  onMounted(() => {
    mounted = true
    document.addEventListener('visibilitychange', resume)
    if (memory.value) schedule()
    else if (visible()) void refreshMemory()
  })
  onBeforeUnmount(() => {
    mounted = false
    document.removeEventListener('visibilitychange', resume)
    pause()
  })
  return { memory, memoryStale, memoryUnsupported, refreshMemory }
}
