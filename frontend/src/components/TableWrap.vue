<script setup lang="ts">
// A table that does not fit its panel is shown as stacked cards (styles/theme.css .gw-cards);
// phones always show cards. Cards name each value with data-label, copied from the table head.
import { onBeforeUnmount, onMounted, ref } from 'vue'

const props = defineProps<{ scrollOnDesktop?: boolean }>()
const root = ref<HTMLElement | null>(null)
let observer: MutationObserver | undefined
let frame = 0
// Measured in table mode and kept in card mode, so switching to cards cannot switch back.
let naturalWidth = 0

function layout() {
  const wrap = root.value
  const table = wrap?.querySelector<HTMLTableElement>(':scope > table')
  if (!wrap || !table) return
  const heads = [...table.querySelectorAll('thead th')].map((head) => head.textContent?.trim() ?? '')
  for (const body of table.tBodies) {
    for (const row of body.rows) {
      for (const [index, cell] of [...row.cells].entries()) {
        if (cell.colSpan === 1 && heads[index]) cell.dataset.label = heads[index]
      }
    }
  }
  if (!props.scrollOnDesktop && !wrap.classList.contains('gw-cards')) naturalWidth = table.scrollWidth
  wrap.classList.toggle('gw-cards', window.innerWidth <= 760 || (!props.scrollOnDesktop && naturalWidth > wrap.clientWidth + 1))
}

function schedule() {
  cancelAnimationFrame(frame)
  frame = requestAnimationFrame(layout)
}

function remeasure() {
  root.value?.classList.remove('gw-cards')
  layout()
}

onMounted(() => {
  // Rows are often components of their own, so this component's updates do not cover them.
  observer = new MutationObserver(schedule)
  observer.observe(root.value!, { childList: true, characterData: props.scrollOnDesktop, subtree: true })
  window.addEventListener('resize', remeasure)
  schedule()
})
onBeforeUnmount(() => {
  observer?.disconnect()
  window.removeEventListener('resize', remeasure)
  cancelAnimationFrame(frame)
})
</script>

<template>
  <div ref="root" class="table-wrap"><slot /></div>
</template>
