<script setup lang="ts">
import { computed } from 'vue'
import SettingHelp from '../../components/SettingHelp.vue'
import StatusPill from '../../components/StatusPill.vue'
import { formatFullDate, formatNumber } from '../../format.ts'
import { language } from '../../i18n/core.ts'
import { settingsText as t } from '../../i18n/messages/settings.ts'
import type { MemorySnapshot } from './memory.ts'

const props = defineProps<{ snapshot: MemorySnapshot | null; stale: boolean; unsupported?: boolean; expanded?: boolean }>()
defineEmits<{ refresh: [] }>()
const units = computed(() => new Intl.NumberFormat(language.value, { maximumFractionDigits: 1 }))
function size(bytes: number) {
  if (bytes === 0) return '0 MiB'
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 ** 2) return `${units.value.format(bytes / 1024)} KiB`
  return `${units.value.format(bytes / 1024 ** 2)} MiB`
}

const source = { manual: 'memoryManual', host: 'memoryHost', cgroup: 'memoryGroup', fallback: 'memoryFallback' } as const
const levels = {
  normal: ['healthy', 'normal'], elevated: ['warning', 'memoryElevated'],
  high: ['warning', 'memoryHigh'], critical: ['red', 'memoryCritical'],
} as const
const details = computed(() => {
  const v = props.snapshot
  if (!v) return []
  const fields: Array<[string, number | undefined, (n: number) => string, string?]> = [
    [t('memoryRss'), v.rss_bytes, size], [t('memoryWorking'), v.working_bytes, size, t('memoryWorkingHelp')],
    [t('memoryGo'), v.go_limit_bytes, size, t('memoryGoHelp')], [t('memorySingle'), v.single_request_bytes, size, t('memorySingleHelp')],
    [t('memoryHeld'), v.held_bytes, size], [t('memoryReserved'), v.reserved_bytes, size],
    [t('memoryResponse'), v.response_bytes, size], [t('memoryPeak'), v.peak_bytes, size],
    [t('memoryUpload'), v.uploading, formatNumber], [t('memoryDecode'), v.decoding, formatNumber],
    [t('memoryExecute'), v.executing, formatNumber], [t('memoryPeakActive'), v.peak_active, formatNumber],
    [t('memoryQueue'), v.queue_bytes, size], [t('memoryPeakWait'), v.peak_waiting, formatNumber],
    [t('memoryRejected'), v.rejected, formatNumber, t('memorySince')], [t('memoryExpired'), v.timed_out, formatNumber],
    [t('memoryLarge'), v.too_large, formatNumber], [t('memoryCollect'), v.pressure_gc, formatNumber],
    [t('memoryHost'), v.host_bytes, size], [t('memoryGroup'), v.cgroup_bytes, size],
  ]
  return fields.flatMap(([label, value, format, help]) => value === undefined ? [] : [{ label, value: format(value), help }])
})
</script>

<template>
  <section data-memory-summary class="memory-summary" :aria-label="t('memoryLive')" :data-pressure-level="snapshot?.state">
    <template v-if="snapshot">
      <div class="memory-overview">
        <div>
          <span>{{ t('memoryCurrent') }}</span>
          <strong data-memory-effective>{{ size(snapshot.limit_bytes) }}</strong>
          <small data-memory-source><template v-if="!snapshot.memory_limit_mib">{{ t('memoryAuto') }} · </template>{{ t(source[snapshot.source]) }}</small>
        </div>
        <div class="pressure">
          <span>{{ t('memoryPressure') }}<SettingHelp :label="t('memoryPressure')" :text="t('memoryPressureTip')" /></span>
          <div class="pressure-value">
            <strong data-memory-pressure>{{ snapshot.pressure_percent.toFixed(1) }}%</strong>
            <StatusPill :value="levels[snapshot.state][0]" :label="t(levels[snapshot.state][1])" />
          </div>
          <div class="scale" aria-hidden="true"><div :style="{ width: Math.min(100, snapshot.pressure_percent) + '%' }" /></div>
        </div>
        <div>
          <span>{{ t('memoryCommitted') }}<SettingHelp :label="t('memoryCommitted')" :text="t('committedHelp')" /></span>
          <strong>{{ size(snapshot.committed_bytes) }}</strong>
        </div>
        <div>
          <span>{{ t('memoryActive') }}</span>
          <strong>{{ formatNumber(snapshot.active) }}</strong>
          <small>{{ t('memoryWaiting') }} · {{ formatNumber(snapshot.waiting) }}</small>
        </div>
      </div>
      <p v-if="snapshot.clamped" class="note" role="status">{{ t('memoryClamped', { value: formatNumber(snapshot.memory_limit_mib) }) }}</p>
      <p v-else-if="snapshot.source === 'fallback'" class="note">{{ t('memoryUnknown') }}</p>
      <p v-if="snapshot.state === 'critical' || snapshot.state === 'high'" class="note">{{ t('memoryDraining') }}</p>
      <details v-if="details.length" :open="expanded">
        <summary>{{ t('memoryDetails') }}</summary>
        <dl class="memory-grid">
          <div v-for="item in details" :key="item.label">
            <dt>{{ item.label }}<SettingHelp v-if="item.help" :label="item.label" :text="item.help" /></dt>
            <dd>{{ item.value }}</dd>
          </div>
        </dl>
        <p v-if="snapshot.last_high_ms">{{ t('memoryLastHigh') }} · {{ formatFullDate(snapshot.last_high_ms) }}</p>
      </details>
    </template>
    <p v-else-if="!stale" role="status">{{ t('memoryLoading') }}</p>
    <div v-if="stale" class="refresh" role="status">
      <span>{{ unsupported ? t('memoryUnsupported') : snapshot ? t('memoryStale') : t('memoryMissing') }}</span>
      <button data-memory-refresh type="button" class="text-button" @click="$emit('refresh')">{{ t('memoryReload') }}</button>
    </div>
  </section>
</template>

<style scoped>
.memory-summary {
  min-width: 0;
  overflow-wrap: anywhere;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--gw-surface-2);
  font-size: 13px;
  color: var(--ink-soft);
  container-type: inline-size;
}
.memory-overview {
  display: grid;
  grid-template-columns: 1.05fr 1.25fr 1fr .85fr;
  gap: 16px;
  padding: 15px 16px;
}
.memory-overview > div { display: grid; align-content: start; min-width: 0; gap: 4px; }
.memory-overview > div > span { display: flex; align-items: center; min-height: 24px; }
.memory-overview :deep(.setting-help) { margin-block: -6px; }
.memory-overview strong { font-size: 19px; line-height: 25px; letter-spacing: -.02em; color: var(--ink); }
.memory-overview small { font-size: 13px; color: var(--ink-soft); }
.pressure-value { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.scale { overflow: hidden; height: 5px; border-radius: 8px; background: var(--line); margin: 6px 0 5px; }
.scale > div { height: 100%; background: var(--accent); border-radius: inherit; }
[data-pressure-level="elevated"] .scale > div, [data-pressure-level="high"] .scale > div { background: var(--amber); }
[data-pressure-level="critical"] .scale > div { background: var(--red); }
.memory-summary p { margin: 0; padding: 10px 16px; line-height: 1.6; }
.memory-summary p.note, .refresh { color: var(--amber); border-top: 1px solid var(--line); }
.refresh { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 14px; padding: 10px 16px; }
details { background: var(--paper); border-top: 1px solid var(--line); border-radius: 0 0 10px 10px; }
summary { padding: 10px 16px; font-weight: 600; cursor: pointer; color: var(--gw-ink-2); }
.memory-grid { margin: 0; padding: 4px 16px 16px; display: grid; gap: 12px 16px; grid-template-columns: repeat(4, minmax(0, 1fr)); }
.memory-grid dt { display: flex; align-items: center; min-height: 26px; }
.memory-grid :deep(.setting-help) { margin-block: -5px; }
.memory-grid dd { margin: 2px 0 0; font-size: 13px; font-weight: 600; color: var(--ink); }
@container (max-width: 636px) {
  .memory-overview, .memory-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px 12px; }
}
@container (max-width: 365px) {
  .memory-overview strong { font-size: 15px; }
  .pressure-value { gap: 1px 6px; }
}
</style>
