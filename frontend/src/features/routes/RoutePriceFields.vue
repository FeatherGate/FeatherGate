<script setup lang="ts">
import { computed } from 'vue'
import FormField from '../../components/FormField.vue'
import { routeText as t } from '../../i18n/messages/routes.ts'
import { pricingFields, type PriceForm } from './pricing.ts'

const props = defineProps<{ form: PriceForm }>()
const hasRates = computed(() => props.form.input_price !== '' || props.form.output_price !== ''
  || Object.values(props.form.extended_pricing).some(value => value !== ''))

const help = {
  cached_input_price_nano: 'cachedHelp',
  cache_write_price_nano: 'writeHelp',
  audio_input_price_nano: 'audioHelp',
  audio_minute_price_nano: 'minuteHelp',
  long_context_threshold_tokens: 'thresholdHelp',
  long_context_input_multiplier_milli: 'inputMultiplierHelp',
  long_context_output_multiplier_milli: 'outputMultiplierHelp',
} as const
const groups = [
  { name: 'specialRates', fields: pricingFields.filter(({ key }) => !key.startsWith('long_context_')) },
  { name: 'longContext', fields: pricingFields.filter(({ key }) => key.startsWith('long_context_')) },
] as const
</script>

<template>
  <fieldset class="form-stack">
    <legend>{{ t('cost') }}</legend>
    <slot />
    <div class="form-grid">
      <FormField :label="t('costType')" :help="t('costHelp')" v-slot="control">
        <select v-bind="control" v-model="form.cost_type">
          <option value="free">{{ t('free') }}</option>
          <option value="paid">{{ t('paid') }}</option>
          <option value="unknown">{{ t('unknown') }}</option>
        </select>
      </FormField>
    </div>
    <template v-if="form.cost_type === 'paid'">
      <div class="form-grid">
        <FormField :label="t('inputPrice')" :help="t('inputHelp')" v-slot="control">
          <input v-bind="control" v-model="form.input_price" inputmode="decimal" :placeholder="t('optionalPrice')">
        </FormField>
        <FormField :label="t('outputPrice')" :help="t('outputHelp')" v-slot="control">
          <input v-bind="control" v-model="form.output_price" inputmode="decimal" :placeholder="t('optionalPrice')">
        </FormField>
      </div>
      <div v-for="{ name, fields } in groups" :key="name" class="form-stack">
        <strong class="rate-heading">{{ t(name) }}</strong>
        <div class="form-grid" :class="{ 'form-grid--three': name === 'longContext' }">
          <FormField v-for="{ key, label, scale } in fields" :key="key" :label="label" :help="t(help[key])" v-slot="control">
            <input
              v-bind="control"
              :value="form.extended_pricing[key]"
              type="number"
              :min="scale === 1 ? 1 : 0"
              :step="scale === 1 ? 1 : 'any'"
              :inputmode="scale === 1 ? 'numeric' : 'decimal'"
              :placeholder="t('optional')"
              @input="form.extended_pricing[key] = ($event.target as HTMLInputElement).value"
            >
          </FormField>
        </div>
      </div>
    </template>
    <p v-else-if="hasRates" class="inline-warning" role="status">{{ t('removePrices') }}</p>
  </fieldset>
</template>

<style scoped>
.rate-heading { border-top: 1px solid var(--line); padding-top: 12px; font-size: .8rem; }
</style>
