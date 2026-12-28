<script setup lang="ts">
import { settingsText as t } from '../../i18n/messages/settings.ts'
import { computed } from 'vue'
import type { ImportSettingChange } from '../../types'

defineProps<{ changes: ImportSettingChange[] }>()

const names = computed<Record<string, string>>(() => ({
  memory_limit_mib: t('memoryLimit'),
  'timeouts.connect': t('timeoutConnect'),
  'timeouts.request_body': t('timeoutBody'),
  'timeouts.failover_after': t('timeoutFailover'),
  'timeouts.max_duration': t('timeoutTotal'),
  'timeouts.stream_idle': t('timeoutIdle'),
  'retention.metadata_days': t('retainedDays'),
  'retention.max_error_bytes': t('maxError'),
  'retention.max_content_bytes': t('maxContent'),
  allow_private_upstreams: t('allowPrivate'),
}))

function display(field: string, value: ImportSettingChange['current']) {
  if (value === null) return t('unset')
  if (typeof value === 'boolean') return value ? t('on') : t('off')
  if (field === 'memory_limit_mib') return value === 0 ? t('memoryAuto') : `${value} MiB`
  if (field === 'timeouts.max_duration' && value === 0) return t('unlimited')
  if (field.startsWith('timeouts.')) return t('seconds', { value })
  if (field === 'retention.metadata_days') return t('days', { value })
  if (field.endsWith('_bytes')) return t('bytes', { value })
  return String(value)
}
</script>

<template>
  <section v-if="changes.length" :aria-label="t('changedSettings')">
    <h4>{{ t('settingsDiff') }}</h4>
    <ul>
      <li v-for="item in changes" :key="item.field">
        <strong>{{ names[item.field] ?? item.field }}</strong>
        <span>{{ display(item.field, item.current) }} → {{ display(item.field, item.incoming) }}</span>
      </li>
    </ul>
    <p class="inline-warning">{{ t('settingsWarning') }}</p>
  </section>
</template>

<style scoped>
li { flex-wrap: wrap; overflow-wrap: anywhere; }
</style>
