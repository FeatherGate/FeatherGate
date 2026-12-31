<script setup lang="ts">
import { usageText as t } from '../../i18n/messages/usage.ts'
import { computed } from 'vue'
import { formatMoney, formatNumber } from '../../format.ts'
import { costComposition } from './composition.ts'
import type { CostBreakdown } from './types.ts'

const props = defineProps<{ breakdown?: CostBreakdown | null }>()
const composition = computed(() => costComposition(props.breakdown))
</script>

<template>
  <section v-if="composition" class="panel gw-usage-composition" :aria-label="t('breakdown')">
    <div class="gw-usage-composition-head">
      <h2>{{ t('breakdown') }}</h2>
      <span>{{ t('breakdownDetails', { n: formatNumber(breakdown?.requests), total: formatMoney(composition.total) }) }}</span>
    </div>
    <div class="gw-usage-stack" role="img" :aria-label="composition.parts.map((part) => `${part.label} ${part.share}`).join(', ')">
      <i v-for="part in composition.parts" :key="part.key" :class="`is-${part.key}`" :style="{ flexGrow: part.cost }" :title="`${part.label} ${formatMoney(part.cost)}`" />
    </div>
    <div class="gw-usage-composition-list">
      <div v-for="part in composition.parts" :key="part.key" :class="`is-${part.key}`">
        <span><i />{{ part.label }}</span>
        <strong>{{ formatMoney(part.cost) }}</strong>
        <small>{{ part.share }} · {{ part.detail }}</small>
      </div>
    </div>
  </section>
</template>

<style scoped>
.gw-usage-composition-list > div { overflow-wrap: anywhere; }
</style>
