<script lang="ts">
// A focused button, a hovering pointer and a tap share a single open hint.
let closeCurrent: (() => void) | undefined
</script>

<script setup lang="ts">
import { nextTick, onBeforeUnmount, onDeactivated, ref, useId } from 'vue'
import { commonText as t } from '../i18n/messages/common.ts'

defineProps<{ label: string; text: string; descriptionId?: string }>()
const fallbackId = useId()
const button = ref<HTMLButtonElement>()
const tip = ref<HTMLElement>()
const open = ref(false)
let pinned = false
let timer: number | undefined
let observer: ResizeObserver | undefined

function position() {
  const node = tip.value
  if (!open.value || !node || !button.value) return
  const box = button.value.getBoundingClientRect()
  const middle = box.left + box.width / 2
  const margin = 10
  const { clientWidth, clientHeight } = document.documentElement
  const scrollArea = button.value.closest('.modal-body')?.getBoundingClientRect()
  if (!box.width || box.bottom <= Math.max(scrollArea?.top ?? 0, 0) ||
    box.top >= Math.min(scrollArea?.bottom ?? clientHeight, clientHeight)) return close()
  const above = box.top
  const below = clientHeight - box.bottom
  // Prefer the space above labels so help never covers the input being explained.
  const height = node.scrollHeight + margin * 2
  const up = (button.value.closest('.field-heading') && above >= height) || (above > below && height > below)
  node.style.maxHeight = Math.max(0, (up ? above : below) - margin * 2) + 'px'
  // Leave the other question marks reachable when scanning a column of fields.
  const group = button.value.closest('[data-help-rows]')
  const right = group && Math.max(...Array.from(group.querySelectorAll('.setting-help'), el => el.getBoundingClientRect().right))
  const maxLeft = clientWidth - node.offsetWidth - margin
  const left = right && right + 6 <= maxLeft ? right + 6 : middle - node.offsetWidth / 2
  node.style.left = Math.max(margin, Math.min(left, maxLeft)) + 'px'
  node.style.top = (up ? above - node.offsetHeight - 6 : box.bottom + 6) + 'px'
}

function outside(event: Event) {
  const path = event.composedPath()
  if (button.value && !path.includes(button.value) && tip.value && !path.includes(tip.value)) close()
}
function escape(event: KeyboardEvent) {
  if (event.key !== 'Escape') return
  // The dialog reads defaultPrevented after this capture listener.
  event.preventDefault()
  close()
}
function close() {
  clearTimeout(timer)
  if (!open.value) return
  pinned = open.value = false
  closeCurrent = undefined
  observer?.disconnect()
  document.removeEventListener('pointerdown', outside, true)
  document.removeEventListener('focusin', outside, true)
  document.removeEventListener('keydown', escape, true)
  window.removeEventListener('scroll', position, true)
  window.removeEventListener('resize', position)
}
function show() {
  clearTimeout(timer)
  if (open.value) return
  closeCurrent?.()
  closeCurrent = close
  open.value = true
  document.addEventListener('pointerdown', outside, true)
  document.addEventListener('focusin', outside, true)
  document.addEventListener('keydown', escape, true)
  window.addEventListener('scroll', position, true)
  window.addEventListener('resize', position)
  nextTick(() => {
    if (!open.value || !tip.value) return
    observer = new ResizeObserver(position)
    observer.observe(tip.value)
    position()
  })
}
function toggle() {
  if (pinned) return close()
  show()
  pinned = true
}
function leave() {
  clearTimeout(timer)
  if (!pinned && !button.value?.matches(':focus-visible')) timer = window.setTimeout(close, 220)
}

onDeactivated(close)
onBeforeUnmount(close)
</script>

<template>
  <button ref="button" class="setting-help" type="button" :aria-label="t('aboutSetting', { name: label })"
    :aria-describedby="descriptionId ?? fallbackId" :aria-expanded="open"
    @pointerenter="$event.pointerType === 'mouse' && show()" @pointerleave="leave"
    @focus="button?.matches(':focus-visible') && show()" @click="toggle">
    <svg aria-hidden="true" viewBox="0 0 20 20" width="17" height="17" fill="none" stroke="currentColor" stroke-width="1.55" stroke-linecap="round">
      <circle cx="10" cy="10" r="8.1" />
      <path d="M7.8 7.5a2.25 2.25 0 1 1 3.48 1.88C10.44 9.96 10 10.28 10 11.2M10 14h.01" />
    </svg>
  </button>
  <Teleport to="body">
    <div v-show="open" ref="tip" role="tooltip" :id="descriptionId ?? fallbackId" class="setting-tip"
      @pointerenter="show" @pointerleave="leave">
      <span v-for="line in text.split('\n')" :key="line">{{ line }}</span>
    </div>
  </Teleport>
</template>

<style scoped>
.setting-help {
  display: inline-grid;
  flex: none;
  place-items: center;
  width: 30px;
  height: 30px;
  padding: 0;
  color: var(--gw-ink-3);
  background: transparent;
  border: 0;
  border-radius: 50%;
  cursor: pointer;
}
.setting-help:is(:hover, :focus-visible, [aria-expanded=true]) { color: var(--accent-dark); background: var(--accent-soft); }
.setting-help:focus-visible { outline: 2px solid var(--accent); }
.setting-tip {
  position: fixed;
  z-index: 200;
  width: max-content;
  max-width: min(330px, 100vw - 24px);
  overflow: auto;
  overflow-wrap: anywhere;
  text-wrap: pretty;
  padding: 12px 15px;
  border-radius: 10px;
  background: #182b3b;
  color: white;
  font-size: 14px;
  line-height: 1.65;
  font-weight: 400;
  box-shadow: var(--gw-shadow-pop);
}
.setting-tip span { display: block; }
.setting-tip span + span {
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px solid rgb(255 255 255 / 22%);
  color: #b6f5d9;
}
@media (pointer: coarse) {
  .setting-help { width: 36px; height: 36px; }
}
</style>
