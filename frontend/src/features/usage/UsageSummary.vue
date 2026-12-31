<script setup lang="ts">
import { usageText as t } from '../../i18n/messages/usage.ts'
import { computed } from 'vue'
import SettingHelp from '../../components/SettingHelp.vue'
import { exactUSD, formatCompact, formatDuration, formatNumber, formatRatio } from '../../format.ts'
import { cacheSavingsRate, describeChange, metrics, relativeChange, share, type MetricKey } from './metrics.ts'
import type { UsageMetrics } from './types.ts'
import UsageChange from './UsageChange.vue'

const props = defineProps<{ totals: UsageMetrics & { interrupted?: number }; previous: UsageMetrics; metric: MetricKey }>()
const emit = defineEmits<{ select: [metric: MetricKey] }>()

const joined = (...parts: Array<string | false>) => parts.filter(Boolean).join(' · ')

const cards = computed(() => {
  const totals = props.totals
  const cached = share(totals.cached_input_tokens, totals.input_tokens)
  const saved = cacheSavingsRate(totals)
  const content: Array<{ key: MetricKey; label: string; help?: string; title?: string; note: string }> = [
    {
      key: 'cost', label: t('cost'), help: t('costHelp'), title: totals.cost_nano == null ? '' : `$${exactUSD(totals.cost_nano)}`,
      note: joined(
        totals.paid_requests > 0 && t('paidCount', { n: formatNumber(totals.paid_requests) }),
        totals.unpriced_successes > 0 && t('unpricedCount', { n: formatNumber(totals.unpriced_successes) }),
      ) || t('noPaid'),
    },
    {
      key: 'tokens', label: 'Tokens', title: formatNumber(totals.total_tokens),
      note: joined(
        t('input', { n: formatCompact(totals.input_tokens) }), t('output', { n: formatCompact(totals.output_tokens) }),
        !!cached && t('cacheHitRate', { rate: formatRatio(cached) }),
        totals.estimated_requests > 0 && t('estimated', { n: formatNumber(totals.estimated_requests) }),
      ),
    },
    { key: 'savings', label: t('cacheSavings'), help: t('savingsHelp'), note: totals.savings_nano == null ? t('noBreakdown') : joined(t('currentPrices'), !!saved && t('saved', { rate: formatRatio(saved) })) },
    {
      key: 'requests', label: t('requests'),
      help: totals.interrupted ? t('interruptedHelp') : undefined,
      note: joined(
        t(totals.running ? 'finishedRate' : 'rate', { rate: formatRatio(totals.success_rate) }), t('failures', { n: formatNumber(totals.failures) }),
        totals.interrupted != null && totals.interrupted > 0 && t('interruptedCount', { n: formatNumber(totals.interrupted) }),
        totals.running > 0 && t('active', { n: formatNumber(totals.running) }),
      ),
    },
    { key: 'duration_p95', label: t('latency', { quantile: 'p95' }), help: t('latencyHelp'), note: joined(`p50 ${formatDuration(totals.duration_p50_ms)}`, typeof totals.ttft_p50_ms === 'number' && `TTFT p50 ${formatDuration(totals.ttft_p50_ms)}`) },
  ]
  return content.map((card) => {
    const { get, format, label } = metrics[card.key]
    return {
      ...card, metricLabel: label, value: format(get(totals)),
      change: describeChange(relativeChange(get(totals), get(props.previous))), changeTitle: t('previous', { value: format(get(props.previous)) }),
    }
  })
})
</script>

<template>
  <section class="gw-usage-kpis">
    <div v-for="card in cards" :key="card.key" class="usage-metric">
      <button
        type="button"
        class="gw-usage-kpi"
        :class="{ 'is-active': metric === card.key }"
        :aria-pressed="metric === card.key"
        :title="t('showMetric', { metric: card.metricLabel })"
        @click="emit('select', card.key)"
      >
        <span class="gw-usage-kpi-label">{{ card.label }}</span>
        <span class="gw-usage-kpi-value"><strong :title="card.title">{{ card.value }}</strong><UsageChange v-if="card.change" :change="card.change" :title="card.changeTitle" /></span>
        <span class="gw-usage-kpi-note">{{ card.note }}</span>
      </button>
      <SettingHelp v-if="card.help" :label="card.label" :text="card.help" />
    </div>
  </section>
</template>

<style scoped>
.usage-metric { position: relative; min-width: 0; }
.gw-usage-kpi { width: 100%; height: 100%; }
.gw-usage-kpi-label { min-height: 22px; font-size: 13px; color: var(--gw-ink-2); }
.usage-metric:has(.setting-help) .gw-usage-kpi-label { padding-right: 28px; }
.usage-metric :deep(.setting-help) { position: absolute; top: 6px; right: 6px; }
.gw-usage-kpi-value strong, .gw-usage-kpi-note { white-space: normal; overflow-wrap: anywhere; }
.gw-usage-kpi-note { color: var(--gw-ink-2); }
@media (max-width: 760px) {
  .usage-metric:last-child { grid-column: 1 / -1; }
  .usage-metric :deep(.setting-help) { top: 3px; right: 3px; }
}
</style>
