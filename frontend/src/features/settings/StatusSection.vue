<script setup lang="ts">
import { settingsText as t } from '../../i18n/messages/settings.ts'
import { computed } from 'vue'
import SettingHelp from '../../components/SettingHelp.vue'
import SettingsIcon from './SettingsIcon.vue'
import StatusPill from '../../components/StatusPill.vue'
import { formatBytes, formatDate, formatDuration } from '../../format'
import { running } from '../../providerWork'
import { nextProviderSync } from '../providers/sync.ts'
import type { SystemStatus } from '../../types'
import type { Maintenance } from './status.ts'

const props = defineProps<{ status: SystemStatus | null; statusLoading: boolean; stale: boolean; maintenance: Maintenance | '' }>()
const emit = defineEmits<{ refresh: []; maintain: [action: Maintenance] }>()

const databaseTone = computed(() => {
  const bytes = props.status?.database_bytes ?? 0
  if (bytes > 2 * 1024 ** 3) return 'red'
  if (bytes > 1024 ** 3) return 'yellow'
  return 'healthy'
})
</script>

<template>
  <section class="panel settings-section">
    <header class="panel-header">
      <h2><SettingsIcon name="status" />{{ t('status') }}</h2>
      <button class="button button--quiet" type="button" :disabled="statusLoading" @click="emit('refresh')">{{ t('refresh') }}</button>
    </header>
    <template v-if="status">
      <p v-if="stale" class="inline-warning" role="status">{{ t('statusStale') }}</p>
      <div v-else class="status-hero">
        <div>
          <span class="live-dot" /><strong>{{ t('running') }}</strong>
          <small v-if="Number.isFinite(status.uptime_seconds)">{{ t('uptime', { time: formatDuration(status.uptime_seconds * 1000) }) }}</small>
        </div>
        <StatusPill :value="status.sqlite_status" />
      </div>
      <dl class="detail-grid detail-grid--four">
        <div><dt>{{ t('version') }}</dt><dd>{{ status.version }}</dd><small>{{ status.git_commit }}</small></div>
        <div><dt>{{ t('memory_alloc_bytes' in status ? 'goHeap' : 'memory') }}</dt><dd>{{ formatBytes(status.memory_bytes) }}</dd></div>
        <div><dt>gateway.db</dt><dd>{{ formatBytes(status.database_bytes) }}</dd><StatusPill :value="databaseTone" :label="databaseTone === 'healthy' ? t('normal') : databaseTone === 'yellow' ? '> 1 GB' : '> 2 GB'" /></div>
        <div><dt>{{ t('diskFree') }}</dt><dd>{{ formatBytes(status.disk_free_bytes) }}</dd><small>{{ t('diskTotal', { size: formatBytes(status.disk_total_bytes) }) }}</small></div>
        <div><dt>{{ t('lastSync') }}</dt><dd>{{ formatDate(status.last_provider_sync_at) }}</dd></div>
        <div><dt>{{ t('nextSync') }}</dt><dd>{{ formatDate(status.next_provider_sync_at ? nextProviderSync(status.next_provider_sync_at) : null) }}</dd></div>
        <div><dt>{{ t('lastCleanup') }}</dt><dd>{{ formatDate(status.last_cleanup_at) }}</dd></div>
        <div><dt>SQLite</dt><dd>{{ status.sqlite_status }}</dd></div>
      </dl>
      <div class="maintenance-actions">
        <button class="button button--secondary" type="button" :disabled="Boolean(maintenance) || running.size > 0" @click="emit('maintain', 'sync-all')">{{ maintenance === 'sync-all' ? t('syncing') : t('syncAll') }}</button>
        <div><button class="button button--secondary" type="button" :disabled="Boolean(maintenance)" @click="emit('maintain', 'cleanup')">{{ maintenance === 'cleanup' ? t('cleaning') : t('cleanLogs') }}</button><SettingHelp :label="t('cleanupTitle')" :text="t('cleanExplanation')" /></div>
      </div>
    </template>
    <p v-else class="empty-text">{{ statusLoading ? t('statusLoading') : t('unavailable') }}</p>
    <slot />
  </section>
</template>

<style scoped>
:deep(.memory-summary) { margin-top: 22px; }
.maintenance-actions { flex-wrap: wrap; }
.maintenance-actions > div { display: flex; align-items: center; }
</style>
