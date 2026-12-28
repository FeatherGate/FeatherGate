<script setup lang="ts">
import { routeText as t } from '../../i18n/messages/routes.ts'
import { pricingFields, type PriceForm } from './pricing.ts'

// The dialog owns this reactive form.
defineProps<{ form: PriceForm }>()
</script>

<template>
  <fieldset class="form-stack">
    <legend>{{ t('cost') }}</legend>
    <div class="form-grid">
      <label>{{ t('costType') }}<select v-model="form.cost_type"><option value="free">Free</option><option value="paid">Paid</option><option value="unknown">Unknown</option></select></label>
    </div>
    <div v-if="form.cost_type === 'paid'" class="form-grid">
      <label>{{ t('inputPrice') }}<input v-model="form.input_price" inputmode="decimal" :placeholder="t('optionalPrice')"></label>
      <label>{{ t('outputPrice') }}<input v-model="form.output_price" inputmode="decimal" :placeholder="t('optionalPrice')"></label>
      <label v-for="{ key, label, scale } in pricingFields" :key="key">{{ label }}<input
        :value="form.extended_pricing[key]"
        type="number"
        :min="scale === 1 ? 1 : 0"
        :step="scale === 1 ? 1 : 'any'"
        :inputmode="scale === 1 ? 'numeric' : 'decimal'"
        :placeholder="t('optional')"
        @input="form.extended_pricing[key] = ($event.target as HTMLInputElement).value"
      ></label>
    </div>
  </fieldset>
</template>
