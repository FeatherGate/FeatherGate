<script setup lang="ts">
import { businessDayRange } from '../../i18n/time.ts'
import { onMounted, ref, shallowRef } from 'vue'
import { api } from '../../api.ts'
import { exactUSD, formatMoney, formatNumber } from '../../format.ts'
import { settingsText as t } from '../../i18n/messages/settings.ts'
import { useLatestRead } from '../../useLatestRead.ts'

interface ProbeUsage {
  day: string
  attempts: number
  catalog: number
  text: number
  tokens: number
  cost_nano: number
  unknown_cost: number
}

function validUsage(value: unknown): value is ProbeUsage {
  const data = value as ProbeUsage | null
  if (!data || typeof data.day !== 'string' || !/^\d{4}-\d{2}-\d{2}$/.test(data.day)
    || !Number.isFinite(Date.parse(data.day)) || new Date(data.day).toISOString().slice(0, 10) !== data.day) return false
  const { attempts, catalog, text, tokens, cost_nano, unknown_cost } = data
  return [attempts, catalog, text, tokens, cost_nano, unknown_cost].every(n => Number.isSafeInteger(n) && n >= 0)
    && attempts === catalog + text && unknown_cost <= text
}

const usage = shallowRef<ProbeUsage>()
const loading = ref(false)
const failed = ref(false)
const read = useLatestRead()

// This is an accounting snapshot. Reading it never starts an upstream check.
async function refresh() {
  const signal = read.start()
  loading.value = true
  try {
    const value = await api<unknown>('/route-health/probes', { signal })
    if (signal.aborted) return
    if (!validUsage(value)) throw new TypeError()
    usage.value = value
    failed.value = false
  } catch {
    if (!signal.aborted) failed.value = true
  } finally {
    if (!signal.aborted) loading.value = false
  }
}
onMounted(refresh)
</script>

<template>
  <section class="probe-summary" data-probe-summary :aria-label="t('probeUsage')">
    <header>
      <strong>{{ t('probeUsage') }}</strong>
      <span v-if="usage">{{ businessDayRange(usage.day) }}</span>
      <button type="button" class="text-button" data-probe-refresh :disabled="loading" @click="refresh">{{ t('probeRefresh') }}</button>
    </header>
    <p v-if="failed" class="warning" role="status">{{ t(usage ? 'probeStale' : 'probeMissing') }}</p>
    <p v-else-if="loading && !usage" role="status">{{ t('probeLoading') }}</p>
    <template v-if="usage">
      <dl>
        <div><dt>{{ t('probeAttempts') }}</dt><dd>{{ formatNumber(usage.attempts) }}</dd></div>
        <div><dt>{{ t('probeCatalogCount') }}</dt><dd>{{ formatNumber(usage.catalog) }}</dd></div>
        <div><dt>{{ t('probeTextCount') }}</dt><dd>{{ formatNumber(usage.text) }}</dd></div>
        <div><dt>{{ t('probeTokens') }}</dt><dd>{{ formatNumber(usage.tokens) }}</dd></div>
        <div><dt>{{ t('probeCost') }}</dt><dd :title="exactUSD(usage.cost_nano) + ' USD'">{{ formatMoney(usage.cost_nano) }}</dd></div>
      </dl>
      <p v-if="usage.unknown_cost" class="warning">{{ t('probeUnknown', { count: formatNumber(usage.unknown_cost) }) }}</p>
    </template>
  </section>
</template>

<style scoped>
.probe-summary {
  margin-top: 18px;
  padding: 12px 16px;
  font-size: 13px;
  color: var(--ink-soft);
  background: var(--gw-surface-2);
  border: 1px solid var(--line);
  border-radius: 10px;
}
header { display: flex; flex-wrap: wrap; align-items: center; gap: 4px 12px; }
strong { color: var(--gw-ink-2); }
button { margin-left: auto; }
dl { display: grid; grid-template-columns: repeat(5, minmax(0, 1fr)); gap: 10px; margin: 10px 0 0; }
dd { font-weight: 600; font-size: 16px; color: var(--ink); margin: 2px 0 0; }
p { margin: 10px 0 0; }
.warning { color: var(--amber); }
@container settings (max-width: 700px) {
  dl { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  button { margin-left: 0; }
}
</style>
