<script setup lang="ts">
import { onDeactivated, ref, useId, watch } from 'vue'
import { columnPickerText as t } from '../../i18n/messages/columnPicker.ts'
import { commonText } from '../../i18n/messages/common.ts'
import ColumnPicker from './ColumnPicker.vue'

const id = useId()
const open = ref(false)
const compact = ref(false)
const trigger = ref<HTMLButtonElement>()
const panel = ref<HTMLElement>()

function position() {
  const box = trigger.value?.getBoundingClientRect()
  const node = panel.value
  if (!box || !node) return
  const { clientWidth, clientHeight } = document.documentElement
  if (box.bottom <= 0 || box.top >= clientHeight) {
    open.value = false
    return
  }
  const margin = 10
  const above = box.top > clientHeight - box.bottom
  const space = above ? box.top : clientHeight - box.bottom
  // A short viewport may not fit even a single choice beside the trigger.
  // Use the height of the viewport and provide a close action in that case.
  compact.value = space < 240
  node.style.maxHeight = (compact.value ? clientHeight - 2 * margin : space - margin - 6) + 'px'
  node.style.top = compact.value ? margin + 'px' : above ? 'auto' : box.bottom + 6 + 'px'
  node.style.bottom = !compact.value && above ? clientHeight - box.top + 6 + 'px' : 'auto'
  node.style.left = Math.max(margin, Math.min(box.right, clientWidth - margin) - node.offsetWidth) + 'px'
}

function outside(event: Event) {
  const path = event.composedPath()
  if (trigger.value && panel.value && !path.includes(trigger.value) && !path.includes(panel.value)) open.value = false
}

function close() {
  open.value = false
  trigger.value?.focus({ preventScroll: true })
}

function escape(event: KeyboardEvent) {
  if (event.key !== 'Escape') return
  event.preventDefault()
  close()
}

watch(open, (show, _, cleanup) => {
  if (!show) return
  position()
  panel.value?.querySelector<HTMLInputElement>('input:enabled')?.focus({ preventScroll: true })
  document.addEventListener('pointerdown', outside, true)
  document.addEventListener('focusin', outside, true)
  document.addEventListener('keydown', escape, true)
  window.addEventListener('resize', position)
  window.addEventListener('scroll', position)
  cleanup(() => {
    document.removeEventListener('pointerdown', outside, true)
    document.removeEventListener('focusin', outside, true)
    document.removeEventListener('keydown', escape, true)
    window.removeEventListener('resize', position)
    window.removeEventListener('scroll', position)
  })
}, { flush: 'post' })
onDeactivated(() => { open.value = false })
</script>

<template>
  <button ref="trigger" class="button button--secondary" type="button" data-column-toggle
    :aria-expanded="open" :aria-controls="open ? id : undefined" aria-haspopup="dialog" @click="open = !open">
    {{ t('toggle') }}
    <svg aria-hidden="true" viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.5">
      <path d="m3 6 5 5 5-5" />
    </svg>
  </button>
  <div v-if="open" ref="panel" :id="id" class="column-panel" role="dialog" :aria-label="t('toggle')" data-column-panel>
    <div v-if="compact" class="column-heading">
      <strong>{{ t('toggle') }}</strong>
      <button class="text-button" type="button" data-column-done @click="close">{{ commonText('done') }}</button>
    </div>
    <ColumnPicker />
  </div>
</template>

<style scoped>
button[aria-expanded=true] { color: var(--accent-dark); border-color: var(--accent); }
button[aria-expanded=true] svg { transform: rotate(180deg); }
.column-heading { display: flex; flex: none; align-items: center; justify-content: space-between; margin-bottom: 4px; }
.column-heading button { min-height: 34px; }
.column-panel {
  position: fixed;
  z-index: 40;
  display: flex;
  flex-direction: column;
  width: min(410px, 100% - 20px);
  padding: 16px;
  overflow: auto;
  overscroll-behavior: contain;
  border: 1px solid var(--line);
  border-radius: var(--radius);
  background: var(--paper);
  box-shadow: var(--gw-shadow-pop);
}
@media (max-width: 420px), (max-height: 450px) {
  .column-heading { display: flex; flex: none; align-items: center; justify-content: space-between; margin-bottom: 4px; }
.column-heading button { min-height: 34px; }
.column-panel { padding: 12px; }
}
</style>
