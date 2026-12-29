import { computed, onBeforeUnmount, onMounted, shallowRef, watch, type Ref } from 'vue'

// TableWrap uses the same tr in table and card mode. Follow the link only on
// navigation or when the target first becomes available, never on health polls.
export function useRecordTarget(
  kind: 'route' | 'provider', rows: Readonly<Ref<{ id: number }[]>>,
  loading: Readonly<Ref<boolean>>, error: Readonly<Ref<string>>,
  reload: () => void, applySearch?: (query: string) => void,
) {
  const target = shallowRef<{ id: number }>()
  const found = computed(() => target.value && rows.value.some(row => row.id === target.value?.id))
  const missing = computed(() => target.value && !found.value && !loading.value && !error.value)

  let initial = true
  function follow() {
    const [page, query] = window.location.hash.slice(1).replace(/^\//, '').split('?')
    if (page !== kind + 's') return
    const params = new URLSearchParams(query)
    const raw = params.get('id') ?? ''
    const id = Number(raw)
    target.value = /^[1-9]\d*$/.test(raw) && Number.isSafeInteger(id) ? { id } : undefined
    applySearch?.(target.value ? '' : params.get('q') ?? '')
    // A health refresh can refer to a route created since this page was opened.
    // Re-read once per navigation, never in a reactive loop on a missing ID.
    if (!initial && target.value && !found.value) reload()
  }

  let frame = 0
  watch([target, found, missing], () => {
    cancelAnimationFrame(frame)
    if (!target.value || (!found.value && !missing.value)) return
    const id = found.value ? `${kind}-${target.value.id}` : `${kind}-missing`
    // TableWrap measures the table on the first frame after rows change.
    frame = requestAnimationFrame(() => {
      frame = requestAnimationFrame(() => document.getElementById(id)?.scrollIntoView({ block: 'center' }))
    })
  }, { flush: 'post' })

  onMounted(() => {
    follow()
    initial = false
    window.addEventListener('hashchange', follow)
  })
  onBeforeUnmount(() => {
    cancelAnimationFrame(frame)
    window.removeEventListener('hashchange', follow)
  })
  return { target, missing, follow }
}
