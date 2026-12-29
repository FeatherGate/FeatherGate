<script lang="ts">
import type { Ref } from 'vue'

// Open dialogs, the topmost last.
const open: Array<{ front: boolean; panel: Ref<HTMLElement | null> }> = []
</script>

<script setup lang="ts">
import { commonText as t } from '../i18n/messages/common.ts'
import { onActivated, onBeforeUnmount, onDeactivated, onMounted, ref } from 'vue'

const props = withDefaults(
  defineProps<{
    title: string
    wide?: boolean
    closeLabel?: string
    // With unsaved changes, only the buttons close the dialog.
    dirty?: boolean
    // Shown next to the buttons, which stay in view in a long dialog.
    error?: string
    // What was submitted cannot be changed until the answer is there; the buttons still work.
    busy?: boolean
    // Stays above dialogs that open later, as its place in the page makes it look.
    front?: boolean
  }>(),
  { wide: false, dirty: false, error: '', busy: false, front: false },
)

const emit = defineEmits<{ close: [] }>()

const panel = ref<HTMLElement | null>(null)
const own = { front: props.front, panel }
let before: Element | null = null

function dismiss() {
  if (!props.dirty) emit('close')
}

// The page behind the dialog must not be reachable by keyboard: its buttons would act on it.
function keepFocus(event: KeyboardEvent) {
  const stops = [...panel.value!.querySelectorAll<HTMLElement>('a[href], button, input, select, textarea, summary')]
    .filter((stop) => !stop.matches(':disabled, [inert] *') && stop.getClientRects().length)
  const edge = event.shiftKey ? stops[0] : stops.at(-1)
  const active = document.activeElement
  if (active !== edge && active !== panel.value && panel.value!.contains(active)) return
  event.preventDefault()
  ;(event.shiftKey ? stops.at(-1) : stops[0])?.focus()
}

function onKeydown(event: KeyboardEvent) {
  if (open.at(-1) !== own) return
  if (event.key === 'Escape' && !event.defaultPrevented) dismiss()
  if (event.key === 'Tab') keepFocus(event)
}

// A page kept alive in the background keeps its dialog, which must not count as open meanwhile.
function show() {
  if (open.includes(own)) return
  const front = props.front ? -1 : open.findIndex((dialog) => dialog.front)
  open.splice(front < 0 ? open.length : front, 0, own)
  document.addEventListener('keydown', onKeydown)
  document.body.classList.add('modal-open')
  if (open.at(-1) !== own) return
  before = document.activeElement
  panel.value?.focus({ preventScroll: true })
}

function hide() {
  if (!open.includes(own)) return
  document.removeEventListener('keydown', onKeydown)
  const topmost = open.at(-1) === own
  open.splice(open.indexOf(own), 1)
  if (!open.length) document.body.classList.remove('modal-open')
  if (!topmost) return
  // The keyboard goes back to where it was, unless another dialog has opened below since.
  const next = open.at(-1)?.panel.value
  const target = next && !next.contains(before) ? next : before
  if (target instanceof HTMLElement) target.focus({ preventScroll: true })
}

onMounted(show)
onActivated(show)
onDeactivated(hide)
onBeforeUnmount(hide)
</script>

<template>
  <div class="modal-backdrop" role="presentation" @mousedown.self="dismiss">
    <section
      ref="panel"
      tabindex="-1"
      class="modal-panel"
      :class="{ 'modal-panel--wide': props.wide }"
      role="dialog"
      aria-modal="true"
      :aria-label="props.title"
    >
      <header class="modal-header">
        <h2>{{ props.title }}</h2>
        <button class="icon-button" type="button" :aria-label="props.closeLabel ?? t('close')" @click="emit('close')">×</button>
      </header>
      <div class="modal-body" :inert="props.busy"><slot /></div>
      <footer v-if="$slots.footer" class="modal-footer" :class="{ 'modal-footer--error': props.error }"><p v-if="props.error" class="form-error" role="alert">{{ props.error }}</p><slot name="footer" /></footer>
    </section>
  </div>
</template>
