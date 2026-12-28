<script setup lang="ts">
import { commonText as t } from '../i18n/messages/common.ts'
import { computed } from 'vue'

const props = defineProps<{ value: string | boolean | null | undefined; label?: string }>()

const normalized = computed(() => String(props.value ?? 'unknown').toLowerCase())
const tone = computed(() => {
  if (normalized.value === 'running') return 'info'
  if (['true', 'ready', 'available', 'enabled', 'success', 'supported', 'healthy', 'free'].includes(normalized.value)) return 'good'
  if (['false', 'disabled', 'unavailable', 'failed', 'error', 'unsupported', 'red'].includes(normalized.value)) return 'bad'
  if (['pending', 'pending_config', 'unknown', 'estimated', 'warning', 'yellow'].includes(normalized.value)) return 'warn'
  return 'neutral'
})

const text = computed(() => {
  if (props.label) return props.label
  const labels: Record<string, string> = {
    true: t('enabled'),
    false: t('disabled'),
    ready: t('ready'),
    pending_config: t('pending'),
    available: t('available'),
    unavailable: t('unavailable'),
    supported: t('supported'),
    unsupported: t('unsupported'),
    unknown: t('unknown'),
    estimated: t('estimated'),
    success: t('success'),
    failed: t('failed'),
    free: t('free'),
    paid: t('paid'),
  }
  return labels[normalized.value] ?? String(props.value ?? t('unknown'))
})
</script>

<template>
  <span class="status-pill" :class="`status-pill--${tone}`"><i aria-hidden="true" />{{ text }}</span>
</template>
