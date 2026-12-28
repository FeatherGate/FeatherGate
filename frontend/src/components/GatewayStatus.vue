<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { commonText as t } from '../i18n/messages/common.ts'
import { displayTimeZone } from '../i18n/time.ts'
import { api } from '../api'

const online = ref<boolean | null>(null)
const controller = new AbortController()
let timer: number | undefined
let pending = false

async function check() {
  if (pending) return
  pending = true
  try {
    await api('/system/status', { signal: controller.signal })
    online.value = true
  } catch {
    if (!controller.signal.aborted) online.value = false
  } finally {
    pending = false
  }
}

onMounted(() => {
  void check()
  timer = window.setInterval(check, 60_000)
})
onBeforeUnmount(() => {
  window.clearInterval(timer)
  controller.abort()
})
</script>

<template>
  <div class="sidebar__footer" :class="{ 'gw-pages-status-warning': online === false }" role="status">
    <span class="live-dot" />
    <div>
      <strong>{{ online === null ? t('connect') : online ? 'Gateway online' : t('offline') }}</strong>
      <small>{{ displayTimeZone }}</small>
    </div>
  </div>
</template>
