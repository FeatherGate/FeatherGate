<script setup lang="ts">
import { computed } from 'vue'
import SettingHelp from '../../components/SettingHelp.vue'
import FormField from '../../components/FormField.vue'
import { routeText as t } from '../../i18n/messages/routes.ts'
import { pricingFields, type PriceForm } from './pricing.ts'

const props = defineProps<{ form: PriceForm }>()
const hasRates = computed(() => props.form.input_price !== '' || props.form.output_price !== ''
  || Object.values(props.form.extended_pricing).some(value => value !== ''))

const groups = [
  { name: 'specialRates', help: 'specialRatesHelp', fields: pricingFields.filter(({ key }) => !key.startsWith('long_context_')) },
  { name: 'longContext', help: 'longContextHelp', fields: pricingFields.filter(({ key }) => key.startsWith('long_context_')) },
] as const
</script>

<template>
  <fieldset class="form-stack">
    <legend>{{ t('cost') }} <SettingHelp :label="t('cost')" :text="t('costHelp')" /></legend>
    <slot />
    <div class="form-grid">
      <FormField :label="t('costType')" v-slot="control">
        <select v-bind="control" v-model="form.cost_type">
          <option value="free">{{ t('free') }}</option>
          <option value="paid">{{ t('paid') }}</option>
          <option value="unknown">{{ t('unknown') }}</option>
        </select>
      </FormField>
    </div>
    <template v-if="form.cost_type === 'paid'">
      <div class="form-grid">
        <FormField :label="t('inputPrice')" v-slot="control">
          <input v-bind="control" v-model="form.input_price" inputmode="decimal" :placeholder="t('optionalPrice')">
        </FormField>
        <FormField :label="t('outputPrice')" v-slot="control">
          <input v-bind="control" v-model="form.output_price" inputmode="decimal" :placeholder="t('optionalPrice')">
        </FormField>
      </div>
      <div v-for="{ name, help, fields } in groups" :key="name" class="form-stack">
        <strong class="rate-heading">{{ t(name) }} <SettingHelp :label="t(name)" :text="t(help)" /></strong>
        <div class="form-grid" :class="{ 'form-grid--three': name === 'longContext' }">
          <FormField v-for="{ key, label, scale } in fields" :key="key" :label="label" v-slot="control">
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
.rate-heading { display: flex; align-items: center; gap: 4px; border-top: 1px solid var(--line); padding-top: 12px; font-size: .8rem; }
</style>
