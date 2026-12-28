<script setup lang="ts">
// Says which prices were filled in from the official documentation, if any.
import { providerText as t } from '../../i18n/messages/providers.ts'
import { computed } from 'vue'
import { formatFullDate } from '../../format.ts'
import type { DiscoveredModel } from '../../types.ts'
import { documentedExtras, documentedPricing } from '../routes/pricing.ts'

const props = defineProps<{ model: DiscoveredModel }>()
const documented = computed(() => documentedPricing(props.model))
const fetched = computed(() => {
  const value = documented.value?.price.fetched_at
  return typeof value === 'string' ? value : ''
})
const extras = computed(() => (documented.value ? documentedExtras(documented.value.price) : []))
const minute = computed(() => {
  const nano = documented.value?.price.audio_minute_price_nano
  return nano == null ? '' : `$${nano / 1e9}`
})
const link = computed(() => {
  const url = documented.value?.price.url
  return typeof url === 'string' && /^https:\/\/developers\.openai\.com\/api\/docs\/models\/[\w.-]+$/.test(url) ? url : ''
})
</script>

<template>
  <!-- Always present, so the spacing of the form does not depend on the price. -->
  <div>
    <template v-if="documented">
      <div class="privacy-note">
        <template v-if="documented.kind === 'tokens'">
          <strong>{{ t('officialPrices') }}</strong>
          <span>{{ t('priceHint') }}</span>
          <a v-if="link" :href="link" target="_blank" rel="noopener noreferrer">{{ t('viewPrices') }}</a>
        </template>
        <template v-else>
          <strong>{{ t('transcriptionPrice') }}</strong>
          <span>{{ t('transcriptionHint', { price: minute }) }}</span>
        </template>
        <small v-if="fetched" :title="fetched">{{ t('fetched', { when: formatFullDate(fetched) }) }}</small>
      </div>
      <p v-if="extras.length" class="muted">{{ t('extraPrices', { details: extras.join(' · ') }) }}</p>
      <p v-if="minute && documented.kind === 'tokens'" class="muted">{{ t('minutePrice', { price: minute }) }}</p>
    </template>
  </div>
</template>
